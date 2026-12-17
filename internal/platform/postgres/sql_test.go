package postgres_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestDownMigrationReversesSchema(t *testing.T) {
	root := moduleRoot(t)
	upBytes, err := os.ReadFile(filepath.Join(root, "migrations", "000001_init.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	downBytes, err := os.ReadFile(filepath.Join(root, "migrations", "000001_init.down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	up := string(upBytes)
	down := string(downBytes)
	if strings.Contains(down, "CASCADE") {
		t.Fatal("down удаляет объекты явно, без CASCADE")
	}

	tables, refs := schemaRefs(up)
	types := findAll(`(?m)^CREATE TYPE (\w+)`, up)
	funcs := findAll(`(?m)^CREATE(?: OR REPLACE)? FUNCTION (\w+)`, up)
	if len(tables) == 0 || len(types) == 0 || len(funcs) == 0 {
		t.Fatalf("разбор up: tables %d types %d funcs %d", len(tables), len(types), len(funcs))
	}

	dropTables := findAll(`(?m)^DROP TABLE (\w+)\s*;`, down)
	dropTypes := findAll(`(?m)^DROP TYPE (\w+)\s*;`, down)
	dropFuncs := findAll(`(?m)^DROP FUNCTION (\w+)\s*\(\s*\)\s*;`, down)
	assertSameSet(t, "таблицы", tables, dropTables)
	assertSameSet(t, "типы", types, dropTypes)
	assertSameSet(t, "функции", funcs, dropFuncs)

	tableAt := statementPos(`(?m)^DROP TABLE (\w+)\s*;`, down)
	typeAt := statementPos(`(?m)^DROP TYPE (\w+)\s*;`, down)
	if maxIndex(tableAt) > minIndex(typeAt) {
		t.Fatal("типы enum удаляются после таблиц")
	}
	for _, ref := range refs {
		from, to := ref[0], ref[1]
		if from == to {
			continue
		}
		if tableAt[from] > tableAt[to] {
			t.Fatalf("%s ссылается на %s, но удаляется позже", from, to)
		}
	}
}

func schemaRefs(up string) ([]string, [][2]string) {
	tableRe := regexp.MustCompile(`^CREATE TABLE (\w+)`)
	refRe := regexp.MustCompile(`REFERENCES\s+(\w+)`)
	var tables []string
	var refs [][2]string
	current := ""
	for _, line := range strings.Split(up, "\n") {
		if m := tableRe.FindStringSubmatch(line); m != nil {
			current = m[1]
			tables = append(tables, current)
			continue
		}
		if current == "" {
			continue
		}
		for _, m := range refRe.FindAllStringSubmatch(line, -1) {
			refs = append(refs, [2]string{current, m[1]})
		}
	}
	return tables, refs
}

func findAll(pattern, text string) []string {
	re := regexp.MustCompile(pattern)
	matches := re.FindAllStringSubmatch(text, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

func assertSameSet(t *testing.T, kind string, want, got []string) {
	t.Helper()
	have := map[string]int{}
	for _, name := range got {
		have[name]++
	}
	for _, name := range want {
		if have[name] != 1 {
			t.Errorf("%s %s встречается в down %d раз", kind, name, have[name])
		}
		delete(have, name)
	}
	for name := range have {
		t.Errorf("лишний объект %s в down: %s", kind, name)
	}
}

func statementPos(pattern, text string) map[string]int {
	re := regexp.MustCompile(pattern)
	out := map[string]int{}
	for _, match := range re.FindAllStringSubmatchIndex(text, -1) {
		name := text[match[2]:match[3]]
		out[name] = match[0]
	}
	return out
}

func maxIndex(pos map[string]int) int {
	highest := -1
	for _, i := range pos {
		if i > highest {
			highest = i
		}
	}
	return highest
}

func minIndex(pos map[string]int) int {
	lowest := int(^uint(0) >> 1)
	for _, i := range pos {
		if i < lowest {
			lowest = i
		}
	}
	return lowest
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod не найден")
		}
		dir = parent
	}
}
