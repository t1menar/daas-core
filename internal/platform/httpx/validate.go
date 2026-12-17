package httpx

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// maxBodyBytes ограничивает тело до проверки схемы. Обновление CI умещается в этот предел.
var maxBodyBytes int64 = 8 << 20

var (
	uuidRE  = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	slugRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)
	nameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	repoRE  = regexp.MustCompile(`^(https://[^\s]+|file:///demo/[A-Za-z0-9._/-]+)$`)
	shaRE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	keyRE   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	linkRE  = regexp.MustCompile(`^https?://`)
	intRE   = regexp.MustCompile(`^-?[0-9]+$`)
)

const (
	kindString = iota + 1
	kindInt
	kindBool
	kindArray
	kindObject
)

type schema struct {
	kind     int
	required []string
	props    map[string]schema
	item     *schema
	minLen   int
	maxLen   int
	hasMin   bool
	min      int
	hasMax   bool
	max      int
	pattern  *regexp.Regexp
	enum     []string
	format   string
}

type segment struct {
	lit    string
	name   string
	format string
}

type qrule struct {
	name   string
	format string
	min    int
	max    int
	enum   []string
}

type operation struct {
	method string
	segs   []segment
	query  []qrule
	body   *schema
	update bool
}

var paramFormat = map[string]string{
	"tenantId":        "uuid",
	"serviceId":       "uuid",
	"jobId":           "uuid",
	"dlqId":           "uuid",
	"nodeId":          "uuid",
	"sourceServiceId": "uuid",
	"targetNodeId":    "uuid",
	"slug":            "slug",
}

func validateRequest(r *http.Request) *Error {
	op, ok := matchOperation(r.Method, r.URL.Path)
	if !ok {
		return nil
	}
	var set problemSet
	validatePath(op, r.URL.Path, &set)
	validateQuery(op.query, r.URL.Query(), &set)
	if op.body != nil {
		if err := validateBody(r, op, &set); err != nil {
			return err
		}
	}
	return set.err()
}

func matchOperation(method, path string) (operation, bool) {
	parts := splitPath(path)
	for _, op := range operations {
		if op.method != method || len(op.segs) != len(parts) {
			continue
		}
		matched := true
		for i, seg := range op.segs {
			if seg.name == "" && seg.lit != parts[i] {
				matched = false
				break
			}
		}
		if matched {
			return op, true
		}
	}
	return operation{}, false
}

func splitPath(path string) []string {
	if path == "" || !strings.HasPrefix(path, "/") {
		return []string{path}
	}
	trimmed := strings.TrimPrefix(path, "/")
	if trimmed == "" {
		return []string{}
	}
	if strings.HasSuffix(path, "/") {
		return append(strings.Split(strings.TrimSuffix(trimmed, "/"), "/"), "")
	}
	return strings.Split(trimmed, "/")
}

func validatePath(op operation, path string, set *problemSet) {
	parts := splitPath(path)
	if len(parts) != len(op.segs) {
		return
	}
	for i, seg := range op.segs {
		if seg.name == "" {
			continue
		}
		if !formatOK(seg.format, parts[i]) {
			set.add(seg.name, "invalid")
		}
	}
}

func formatOK(format, value string) bool {
	switch format {
	case "uuid":
		return uuidRE.MatchString(value)
	case "slug":
		return slugRE.MatchString(value)
	default:
		return value != ""
	}
}

func validateQuery(rules []qrule, values url.Values, set *problemSet) {
	for _, rule := range rules {
		got, ok := values[rule.name]
		if !ok {
			continue
		}
		for _, value := range got {
			if !rule.allows(value) {
				set.add(rule.name, "invalid")
				break
			}
		}
	}
}

func (rule qrule) allows(value string) bool {
	switch rule.format {
	case "uuid":
		return uuidRE.MatchString(value)
	case "enum":
		return contains(rule.enum, value)
	case "int":
		if !intRE.MatchString(value) {
			return false
		}
		number, err := strconv.Atoi(value)
		if err != nil {
			return false
		}
		return number >= rule.min && number <= rule.max
	default:
		return false
	}
}

func validateBody(r *http.Request, op operation, set *problemSet) *Error {
	if !jsonContent(r.Header.Get("Content-Type")) {
		set.malformed = true
		return nil
	}
	body, err := readBody(r)
	if err != nil {
		return err
	}
	if int64(len(body)) > maxBodyBytes {
		if op.update {
			return NewError("DIFF_TOO_LARGE", "", nil)
		}
		return NewError("VALIDATION_ERROR", "", nil)
	}
	obj, ok := decodeObject(body)
	if !ok {
		set.malformed = true
		return nil
	}
	checkRoot(*op.body, obj, set)
	return nil
}

func jsonContent(header string) bool {
	header = strings.TrimSpace(strings.ToLower(header))
	if header == "" {
		return true
	}
	media, _, _ := strings.Cut(header, ";")
	return strings.TrimSpace(media) == "application/json"
}

func readBody(r *http.Request) ([]byte, *Error) {
	if r.Body == nil {
		return nil, nil
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, NewError("VALIDATION_ERROR", "", nil)
	}
	r.Body = io.NopCloser(bytes.NewReader(buf))
	return buf, nil
}

func decodeObject(body []byte) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return map[string]any{}, true
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil || dec.More() {
		return nil, false
	}
	obj, ok := value.(map[string]any)
	return obj, ok
}

func checkRoot(s schema, obj map[string]any, set *problemSet) {
	for _, name := range s.required {
		if _, ok := obj[name]; !ok {
			set.add(name, "required")
		}
	}
	for key, value := range obj {
		child, ok := s.props[key]
		if !ok {
			set.add(key, "invalid")
			continue
		}
		if fits(child, value) {
			continue
		}
		if child.kind == kindString && blankString(value) && child.minLen > 0 {
			set.add(key, "required")
			continue
		}
		set.add(key, "invalid")
	}
}

func blankString(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) == ""
}

func fits(s schema, value any) bool {
	if value == nil {
		return false
	}
	switch s.kind {
	case kindString:
		text, ok := value.(string)
		if !ok {
			return false
		}
		if s.minLen > 0 && strings.TrimSpace(text) == "" {
			return false
		}
		if s.maxLen >= 0 && utf8.RuneCountInString(text) > s.maxLen {
			return false
		}
		if s.pattern != nil && !s.pattern.MatchString(text) {
			return false
		}
		if s.format == "uuid" && !uuidRE.MatchString(text) {
			return false
		}
		if s.format == "date-time" {
			if _, err := time.Parse(time.RFC3339, text); err != nil {
				return false
			}
		}
		if len(s.enum) > 0 && !contains(s.enum, text) {
			return false
		}
		return true
	case kindInt:
		number, ok := asInt(value)
		if !ok {
			return false
		}
		if s.hasMin && number < s.min {
			return false
		}
		if s.hasMax && number > s.max {
			return false
		}
		return true
	case kindBool:
		_, ok := value.(bool)
		return ok
	case kindArray:
		items, ok := value.([]any)
		if !ok || s.item == nil {
			return false
		}
		for _, item := range items {
			if !fits(*s.item, item) {
				return false
			}
		}
		return true
	case kindObject:
		obj, ok := value.(map[string]any)
		if !ok {
			return false
		}
		for _, name := range s.required {
			if _, exists := obj[name]; !exists {
				return false
			}
		}
		for key, item := range obj {
			child, exists := s.props[key]
			if !exists || !fits(child, item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func asInt(value any) (int, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Int64()
		if err != nil {
			return 0, false
		}
		return int(parsed), true
	case float64:
		if number != float64(int(number)) {
			return 0, false
		}
		return int(number), true
	default:
		return 0, false
	}
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

type fieldProblem struct {
	name   string
	reason string
}

type problemSet struct {
	items     []fieldProblem
	malformed bool
}

func (set *problemSet) add(name, reason string) {
	if !safeFieldName(name) {
		set.malformed = true
		return
	}
	for _, item := range set.items {
		if item.name == name {
			return
		}
	}
	set.items = append(set.items, fieldProblem{name: name, reason: reason})
}

func (set *problemSet) err() *Error {
	if set == nil || (len(set.items) == 0 && !set.malformed) {
		return nil
	}
	if set.malformed || len(set.items) != 1 {
		return NewError("VALIDATION_ERROR", "", nil)
	}
	item := set.items[0]
	message := "Поле " + item.name + " заполнено неверно"
	if item.reason == "required" {
		message = "Поле " + item.name + " обязательно"
	}
	return &Error{
		Status:  http.StatusBadRequest,
		Code:    "VALIDATION_ERROR",
		Message: message,
		Details: map[string]any{"field": item.name},
	}
}

func strSchema(minLen, maxLen int, format string, pattern *regexp.Regexp, enum []string) schema {
	return schema{kind: kindString, minLen: minLen, maxLen: maxLen, format: format, pattern: pattern, enum: enum}
}

func intSchema(lower, upper int) schema {
	return schema{kind: kindInt, hasMin: true, min: lower, hasMax: true, max: upper}
}

func boolSchema() schema {
	return schema{kind: kindBool}
}

func arraySchema(item schema) schema {
	return schema{kind: kindArray, item: &item}
}

func objectSchema(required []string, props map[string]schema) schema {
	return schema{kind: kindObject, required: required, props: props}
}

func uuidSchema() schema {
	return strSchema(1, -1, "uuid", nil, nil)
}

func textSchema() schema {
	return strSchema(0, -1, "", nil, nil)
}

var (
	logSystems = []string{"logback", "loki", "elk", "manual"}
	linkKinds  = []string{"swagger", "grafana", "kibana", "readme", "repo", "other"}
	jobStates  = []string{"batching", "queued", "running", "waiting_llm", "succeeded", "failed", "cancelled"}
	fileStates = []string{"added", "modified", "deleted", "renamed"}
	hitKinds   = []string{"doc", "code"}
)

func logGroupSchema() schema {
	return objectSchema([]string{"system", "selector"}, map[string]schema{
		"system":      strSchema(1, -1, "", nil, logSystems),
		"selector":    strSchema(1, -1, "", nil, nil),
		"description": textSchema(),
	})
}

func linkSchema() schema {
	return objectSchema([]string{"title", "url", "kind"}, map[string]schema{
		"title": textSchema(),
		"url":   strSchema(1, -1, "", linkRE, nil),
		"kind":  strSchema(1, -1, "", nil, linkKinds),
	})
}

func keyEnvSchema() schema {
	return objectSchema([]string{"name"}, map[string]schema{
		"name":        strSchema(1, -1, "", keyRE, nil),
		"description": textSchema(),
	})
}

func tenantCreateSchema() schema {
	return objectSchema([]string{"name"}, map[string]schema{
		"name":         strSchema(1, 120, "", nil, nil),
		"deploy_token": textSchema(),
	})
}

func tenantPatchSchema() schema {
	return objectSchema(nil, map[string]schema{
		"name":               strSchema(1, 120, "", nil, nil),
		"deploy_token":       textSchema(),
		"clear_deploy_token": boolSchema(),
	})
}

func serviceCreateSchema() schema {
	return objectSchema([]string{"name", "repo_url"}, map[string]schema{
		"name":          strSchema(1, -1, "", nameRE, nil),
		"repo_url":      strSchema(1, -1, "", repoRE, nil),
		"repo_path":     textSchema(),
		"target_branch": textSchema(),
		"team":          textSchema(),
		"description":   textSchema(),
		"aliases":       arraySchema(strSchema(1, -1, "", aliasRE, nil)),
		"log_groups":    arraySchema(logGroupSchema()),
		"links":         arraySchema(linkSchema()),
		"key_env":       arraySchema(keyEnvSchema()),
	})
}

func servicePatchSchema() schema {
	return objectSchema(nil, map[string]schema{
		"team":          textSchema(),
		"description":   textSchema(),
		"aliases":       arraySchema(strSchema(1, -1, "", aliasRE, nil)),
		"target_branch": strSchema(1, -1, "", nil, nil),
		"log_groups":    arraySchema(logGroupSchema()),
		"links":         arraySchema(linkSchema()),
		"key_env":       arraySchema(keyEnvSchema()),
	})
}

func searchSchema() schema {
	return objectSchema([]string{"query"}, map[string]schema{
		"query":               strSchema(1, 500, "", nil, nil),
		"tenant_id":           uuidSchema(),
		"service_ids":         arraySchema(uuidSchema()),
		"kinds":               arraySchema(strSchema(1, -1, "", nil, hitKinds)),
		"stack":               textSchema(),
		"log_selector_prefix": textSchema(),
		"database_name":       textSchema(),
		"broker_name":         textSchema(),
		"limit":               intSchema(1, 50),
	})
}

func updateFileSchema() schema {
	return objectSchema([]string{"path", "status"}, map[string]schema{
		"path":     textSchema(),
		"status":   strSchema(1, -1, "", nil, fileStates),
		"old_path": textSchema(),
	})
}

func updateSchema() schema {
	return objectSchema([]string{"sha", "branch", "files"}, map[string]schema{
		"sha":              strSchema(1, -1, "", shaRE, nil),
		"base_sha":         strSchema(0, -1, "", shaRE, nil),
		"branch":           strSchema(1, -1, "", nil, nil),
		"committed_at":     strSchema(1, -1, "date-time", nil, nil),
		"files":            arraySchema(updateFileSchema()),
		"diff_gzip_base64": textSchema(),
	})
}

func linkStubSchema() schema {
	return objectSchema([]string{"service_id"}, map[string]schema{
		"service_id": uuidSchema(),
	})
}

func route(method, pattern string, body *schema, query []qrule) operation {
	parts := splitPath(pattern)
	segs := make([]segment, len(parts))
	for i, part := range parts {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			name := strings.TrimSuffix(strings.TrimPrefix(part, "{"), "}")
			segs[i] = segment{name: name, format: paramFormat[name]}
			continue
		}
		segs[i] = segment{lit: part}
	}
	return operation{
		method: method,
		segs:   segs,
		query:  query,
		body:   body,
		update: strings.HasSuffix(pattern, "/updates"),
	}
}

func qUUID(name string) qrule { return qrule{name: name, format: "uuid"} }

func qInt(name string, lower, upper int) qrule {
	return qrule{name: name, format: "int", min: lower, max: upper}
}

func qEnum(name string, values ...string) qrule {
	return qrule{name: name, format: "enum", enum: values}
}

var (
	tenantCreate  = tenantCreateSchema()
	tenantPatch   = tenantPatchSchema()
	serviceCreate = serviceCreateSchema()
	servicePatch  = servicePatchSchema()
	searchBody    = searchSchema()
	updateBody    = updateSchema()
	linkStubBody  = linkStubSchema()
)

var operations = []operation{
	route(http.MethodGet, "/internal/tenants/{tenantId}/git-credential", nil, nil),
	route(http.MethodGet, "/api/v1/org", nil, nil),
	route(http.MethodGet, "/api/v1/tenants", nil, nil),
	route(http.MethodPost, "/api/v1/tenants", &tenantCreate, nil),
	route(http.MethodGet, "/api/v1/tenants/{tenantId}", nil, nil),
	route(http.MethodGet, "/api/v1/tenants/{tenantId}/services", nil, []qrule{qInt("limit", 1, 100), qUUID("cursor")}),
	route(http.MethodPost, "/api/v1/tenants/{tenantId}/services", &serviceCreate, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}", nil, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}/passport", nil, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}/sections", nil, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}/sections/{slug}", nil, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}/sections/{slug}/versions", nil, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}/api-operations", nil, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}/integrations", nil, nil),
	route(http.MethodGet, "/api/v1/services/{serviceId}/impact", nil, []qrule{qInt("depth", 1, 5)}),
	route(http.MethodGet, "/api/v1/graph", nil, []qrule{qUUID("tenant_id")}),
	route(http.MethodGet, "/api/v1/graph/pairs/{sourceServiceId}/{targetNodeId}/integrations", nil, nil),
	route(http.MethodPost, "/api/v1/search", &searchBody, nil),
	route(http.MethodGet, "/api/v1/ci/services/{serviceId}/last-documented-sha", nil, nil),
	route(http.MethodPost, "/api/v1/ci/services/{serviceId}/updates", &updateBody, nil),
	route(http.MethodGet, "/api/v1/events", nil, []qrule{qUUID("tenant_id"), qUUID("service_id")}),
	route(http.MethodGet, "/api/v1/ops/jobs", nil, []qrule{qUUID("service_id"), qEnum("status", jobStates...)}),
	route(http.MethodGet, "/api/v1/ops/jobs/{jobId}", nil, nil),
	route(http.MethodPost, "/api/v1/ops/jobs/{jobId}/retry", nil, nil),
	route(http.MethodPost, "/api/v1/ops/jobs/{jobId}/reanalyze", nil, nil),
	route(http.MethodPost, "/api/v1/ops/services/{serviceId}/reanalyze", nil, nil),
	route(http.MethodPost, "/api/v1/ops/jobs/{jobId}/diagnose", nil, nil),
	route(http.MethodPost, "/api/v1/ops/jobs/{jobId}/cancel", nil, nil),
	route(http.MethodGet, "/api/v1/ops/dlq", nil, nil),
	route(http.MethodPost, "/api/v1/ops/dlq/{dlqId}/retry", nil, nil),
	route(http.MethodPost, "/api/v1/ops/dlq/{dlqId}/discard", nil, nil),
	route(http.MethodGet, "/api/v1/ops/stubs", nil, nil),
	route(http.MethodPost, "/api/v1/ops/stubs/{nodeId}/link", &linkStubBody, nil),
	route(http.MethodPatch, "/api/v1/ops/services/{serviceId}", &servicePatch, nil),
	route(http.MethodDelete, "/api/v1/ops/services/{serviceId}", nil, nil),
	route(http.MethodPatch, "/api/v1/ops/tenants/{tenantId}", &tenantPatch, nil),
	route(http.MethodDelete, "/api/v1/ops/tenants/{tenantId}", nil, nil),
}
