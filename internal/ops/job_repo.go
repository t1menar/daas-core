package ops

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type rowQuery interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const jobSelect = `
	SELECT j.id::text, j.service_id::text, s.tenant_id::text, j.kind::text, j.status::text,
		j.base_sha, j.head_sha, j.attempt, j.force_full_reanalysis,
		j.error_code, j.error_message, j.token_usage, j.diagnose_report, j.created_at
	FROM job j
	JOIN service s ON s.id = j.service_id
`

// List читает задачи. Пустой фильтр возвращает все строки.
func (r *Repo) List(ctx context.Context, filter Filter) ([]Job, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var serviceID any
	if filter.ServiceID != nil {
		serviceID = filter.ServiceID.String()
	}
	var status any
	if filter.Status != "" {
		status = filter.Status
	}
	rows, err := conn.Query(ctx, jobSelect+`
		WHERE ($1::uuid IS NULL OR j.service_id = $1::uuid)
		  AND ($2::text IS NULL OR j.status::text = $2)
		ORDER BY j.created_at DESC, j.id DESC
	`, serviceID, status)
	if err != nil {
		return nil, errJobStore
	}
	jobs, err := collectJobs(rows)
	if err != nil {
		return nil, err
	}
	if err := attachSteps(ctx, conn, jobs); err != nil {
		return nil, err
	}
	return jobs, nil
}

// Get читает одну задачу и шаги.
func (r *Repo) Get(ctx context.Context, id uuid.UUID) (Job, error) {
	conn, err := r.connect(ctx)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	return loadJob(ctx, conn, id, false, false)
}

// Retry блокирует строку, применяет решение и пишет outbox в той же транзакции.
func (r *Repo) Retry(ctx context.Context, id uuid.UUID, _ string, decide func(Job) (Decision, error)) (Job, error) {
	var out Job
	err := r.withTx(ctx, func(tx pgx.Tx) error {
		job, err := loadJob(ctx, tx, id, true, true)
		if err != nil {
			return err
		}
		if job.Kind == kindIndex {
			job.PriorPayload, err = loadPrior(ctx, tx, id, "job.index")
			if err != nil {
				return err
			}
		}
		decision, err := decide(job)
		if err != nil {
			return err
		}
		if err := updateJob(ctx, tx, decision.Job); err != nil {
			return err
		}
		if decision.DropCommits {
			if err := deleteCommits(ctx, tx, id); err != nil {
				return err
			}
		}
		if decision.Command == nil {
			return errJobStore
		}
		if err := insertCommand(ctx, tx, *decision.Command); err != nil {
			return err
		}
		decision.Job.Steps = job.Steps
		out = decision.Job
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return out, nil
}

// Spawn блокирует сервис, применяет решение и пишет новую задачу с outbox.
func (r *Repo) Spawn(ctx context.Context, req SpawnRequest, decide func(SpawnView) (Decision, error)) (Accepted, error) {
	var accepted Accepted
	err := r.withTx(ctx, func(tx pgx.Tx) error {
		view, err := loadSpawn(ctx, tx, req)
		if err != nil {
			return err
		}
		decision, err := decide(view)
		if err != nil {
			return err
		}
		if err := insertJob(ctx, tx, decision.Job); err != nil {
			return err
		}
		if decision.Command == nil {
			return errJobStore
		}
		if err := insertCommand(ctx, tx, *decision.Command); err != nil {
			return err
		}
		accepted = Accepted{
			ServiceID:          decision.Job.ServiceID,
			JobID:              decision.Job.ID,
			TargetBranch:       view.Service.TargetBranch,
			TargetBranchSource: view.Service.TargetBranchSource,
			Status:             decision.Job.Status,
		}
		return nil
	})
	if err != nil {
		return Accepted{}, err
	}
	return accepted, nil
}

// Cancel блокирует строку, меняет статус и по решению удаляет job_commit.
func (r *Repo) Cancel(ctx context.Context, id uuid.UUID, decide func(Job) (Decision, error)) (Job, error) {
	var out Job
	err := r.withTx(ctx, func(tx pgx.Tx) error {
		job, err := loadJob(ctx, tx, id, true, false)
		if err != nil {
			return err
		}
		decision, err := decide(job)
		if err != nil {
			return err
		}
		if err := updateJob(ctx, tx, decision.Job); err != nil {
			return err
		}
		if decision.DropCommits {
			if err := deleteCommits(ctx, tx, id); err != nil {
				return err
			}
			decision.Job.Commits = nil
		}
		decision.Job.Steps = job.Steps
		out = decision.Job
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return out, nil
}

func (r *Repo) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, r.dsn)
	if err != nil {
		return nil, errJobStore
	}
	return conn, nil
}

func (r *Repo) withTx(ctx context.Context, fn func(pgx.Tx) error) error {
	conn, err := r.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return errJobStore
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return errJobStore
	}
	return nil
}

func loadSpawn(ctx context.Context, tx pgx.Tx, req SpawnRequest) (SpawnView, error) {
	view := SpawnView{FromJob: req.JobID != nil}
	var serviceID uuid.UUID
	var err error
	if req.JobID != nil {
		view.FoundJob, view.Service, view.Live, err = loadServiceByJob(ctx, tx, *req.JobID)
		if err != nil {
			return SpawnView{}, err
		}
		if view.FoundJob {
			view.FoundService = true
			serviceID = view.Service.ID
		}
	} else if req.ServiceID != nil {
		view.FoundService, view.Service, view.Live, err = loadService(ctx, tx, *req.ServiceID)
		if err != nil {
			return SpawnView{}, err
		}
		if view.FoundService {
			serviceID = view.Service.ID
		}
	}
	if view.FoundService && view.Live {
		view.Active, err = hasActive(ctx, tx, serviceID, req.Kind)
		if err != nil {
			return SpawnView{}, err
		}
	}
	return view, nil
}

func loadService(ctx context.Context, tx pgx.Tx, id uuid.UUID) (bool, ServiceRef, bool, error) {
	var ref ServiceRef
	var idText, tenantText, branch, source string
	var live bool
	err := tx.QueryRow(ctx, `
		SELECT s.id::text, s.tenant_id::text, s.target_branch, s.target_branch_source::text,
			(s.deleted_at IS NULL AND t.deleted_at IS NULL)
		FROM service s
		JOIN tenant t ON t.id = s.tenant_id
		WHERE s.id = $1::uuid
		FOR UPDATE OF s
	`, id.String()).Scan(&idText, &tenantText, &branch, &source, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ServiceRef{}, false, nil
	}
	if err != nil {
		return false, ServiceRef{}, false, errJobStore
	}
	ref, err = serviceRef(idText, tenantText, branch, source)
	if err != nil {
		return false, ServiceRef{}, false, err
	}
	return true, ref, live, nil
}

func loadServiceByJob(ctx context.Context, tx pgx.Tx, jobID uuid.UUID) (bool, ServiceRef, bool, error) {
	var idText, tenantText, branch, source string
	var live bool
	err := tx.QueryRow(ctx, `
		SELECT s.id::text, s.tenant_id::text, s.target_branch, s.target_branch_source::text,
			(s.deleted_at IS NULL AND t.deleted_at IS NULL)
		FROM job j
		JOIN service s ON s.id = j.service_id
		JOIN tenant t ON t.id = s.tenant_id
		WHERE j.id = $1::uuid
		FOR UPDATE OF s
	`, jobID.String()).Scan(&idText, &tenantText, &branch, &source, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ServiceRef{}, false, nil
	}
	if err != nil {
		return false, ServiceRef{}, false, errJobStore
	}
	ref, err := serviceRef(idText, tenantText, branch, source)
	if err != nil {
		return false, ServiceRef{}, false, err
	}
	return true, ref, live, nil
}

func serviceRef(idText, tenantText, branch, source string) (ServiceRef, error) {
	id, err := uuid.Parse(idText)
	if err != nil {
		return ServiceRef{}, errJobStore
	}
	tenant, err := uuid.Parse(tenantText)
	if err != nil {
		return ServiceRef{}, errJobStore
	}
	return ServiceRef{
		ID:                 id,
		TenantID:           tenant,
		TargetBranch:       branch,
		TargetBranchSource: source,
	}, nil
}

func hasActive(ctx context.Context, tx pgx.Tx, serviceID uuid.UUID, kind string) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM job
			WHERE service_id = $1::uuid
			  AND kind::text = $2
			  AND status::text = ANY($3::text[])
		)
	`, serviceID.String(), kind, []string{statusBatching, statusQueued, statusRunning, statusWaiting}).Scan(&active)
	if err != nil {
		return false, errJobStore
	}
	return active, nil
}

func loadJob(ctx context.Context, q rowQuery, id uuid.UUID, lock, withCommits bool) (Job, error) {
	sql := jobSelect + ` WHERE j.id = $1::uuid`
	if lock {
		sql += ` FOR UPDATE OF j`
	}
	job, err := scanJob(q.QueryRow(ctx, sql, id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, errJobNotFound
	}
	if err != nil {
		return Job{}, errJobStore
	}
	loaded := []Job{job}
	if err := attachSteps(ctx, q, loaded); err != nil {
		return Job{}, err
	}
	job = loaded[0]
	if withCommits {
		job.Commits, err = loadCommits(ctx, q, id)
		if err != nil {
			return Job{}, err
		}
	}
	return job, nil
}

func loadCommits(ctx context.Context, q rowQuery, id uuid.UUID) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT sha FROM job_commit WHERE job_id = $1::uuid ORDER BY position ASC, sha ASC
	`, id.String())
	if err != nil {
		return nil, errJobStore
	}
	defer rows.Close()
	commits := []string{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, errJobStore
		}
		commits = append(commits, sha)
	}
	if err := rows.Err(); err != nil {
		return nil, errJobStore
	}
	return commits, nil
}

func loadPrior(ctx context.Context, q rowQuery, id uuid.UUID, key string) ([]byte, error) {
	var payload []byte
	err := q.QueryRow(ctx, `
		SELECT payload
		FROM outbox
		WHERE aggregate_id = $1::uuid
		  AND routing_key = $2
		  AND exchange IN ('daas.jobs', 'daas.retry')
		ORDER BY id DESC
		LIMIT 1
	`, id.String(), key).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errJobStore
	}
	return payload, nil
}

func updateJob(ctx context.Context, tx pgx.Tx, job Job) error {
	tag, err := tx.Exec(ctx, `
		UPDATE job
		SET status = $2::job_status, attempt = $3, error_code = $4
		WHERE id = $1::uuid
	`, job.ID.String(), job.Status, job.Attempt, job.ErrorCode)
	if err != nil {
		return errJobStore
	}
	if tag.RowsAffected() == 0 {
		return errJobNotFound
	}
	return nil
}

func deleteCommits(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM job_commit WHERE job_id = $1::uuid`, id.String()); err != nil {
		return errJobStore
	}
	return nil
}

func insertJob(ctx context.Context, tx pgx.Tx, job Job) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO job (id, service_id, kind, status, attempt, force_full_reanalysis)
		VALUES ($1::uuid, $2::uuid, $3::job_kind, $4::job_status, $5, $6)
	`, job.ID.String(), job.ServiceID.String(), job.Kind, job.Status, job.Attempt, job.ForceFullReanalysis)
	if err != nil {
		return mapJobWrite(err)
	}
	return nil
}

func insertCommand(ctx context.Context, tx pgx.Tx, cmd Command) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO outbox (
			exchange, routing_key, aggregate_type, aggregate_id, payload, tenant_id, service_id
		) VALUES (
			$1, $2, 'job', $3::uuid, $4::jsonb, $5::uuid, $6::uuid
		)
	`, cmd.Exchange, cmd.RoutingKey, cmd.JobID.String(), string(cmd.Payload), cmd.TenantID.String(), cmd.ServiceID.String()); err != nil {
		return errJobStore
	}
	return nil
}

func mapJobWrite(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return errConflict
	}
	return errJobStore
}

func attachSteps(ctx context.Context, q rowQuery, jobs []Job) error {
	if len(jobs) == 0 {
		return nil
	}
	ids := make([]string, len(jobs))
	index := make(map[string]int, len(jobs))
	for i := range jobs {
		if jobs[i].Steps == nil {
			jobs[i].Steps = []Step{}
		}
		ids[i] = jobs[i].ID.String()
		index[ids[i]] = i
	}
	rows, err := q.Query(ctx, `
		SELECT job_id::text, step_code::text, status::text, error_code
		FROM job_step
		WHERE job_id::text = ANY($1::text[])
	`, ids)
	if err != nil {
		return errJobStore
	}
	defer rows.Close()
	for rows.Next() {
		var jobID, code, status string
		var errorCode *string
		if err := rows.Scan(&jobID, &code, &status, &errorCode); err != nil {
			return errJobStore
		}
		pos, ok := index[jobID]
		if !ok {
			continue
		}
		jobs[pos].Steps = append(jobs[pos].Steps, Step{Code: code, Status: status, ErrorCode: errorCode})
	}
	if err := rows.Err(); err != nil {
		return errJobStore
	}
	return nil
}

func collectJobs(rows pgx.Rows) ([]Job, error) {
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, errJobStore
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, errJobStore
	}
	return jobs, nil
}

func scanJob(row pgx.Row) (Job, error) {
	var idText, serviceText, tenantText, kind, status string
	var baseSHA, headSHA, errorCode, errorMessage *string
	var attempt, tokenUsage int
	var force bool
	var report []byte
	var createdAt time.Time
	if err := row.Scan(
		&idText, &serviceText, &tenantText, &kind, &status,
		&baseSHA, &headSHA, &attempt, &force,
		&errorCode, &errorMessage, &tokenUsage, &report, &createdAt,
	); err != nil {
		return Job{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return Job{}, errJobStore
	}
	serviceID, err := uuid.Parse(serviceText)
	if err != nil {
		return Job{}, errJobStore
	}
	tenantID, err := uuid.Parse(tenantText)
	if err != nil {
		return Job{}, errJobStore
	}
	return Job{
		ID:                  id,
		ServiceID:           serviceID,
		TenantID:            tenantID,
		Kind:                kind,
		Status:              status,
		BaseSHA:             baseSHA,
		HeadSHA:             headSHA,
		Attempt:             attempt,
		ForceFullReanalysis: force,
		ErrorCode:           errorCode,
		ErrorMessage:        errorMessage,
		TokenUsage:          tokenUsage,
		DiagnoseReport:      report,
		Steps:               []Step{},
		CreatedAt:           createdAt,
	}, nil
}
