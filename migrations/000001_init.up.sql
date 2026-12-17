-- DaaS: схема PostgreSQL 16. Источник истины.
-- Спека: docs/data/postgres.md
-- Роли daas_migrator, daas_core, daas_analyzer создаёт compose до применения миграции.
-- Пароли в этот файл не входят.


CREATE OR REPLACE FUNCTION set_updated_at()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  NEW.updated_at = now();
  RETURN NEW;
END;
$$;

CREATE TYPE branch_source AS ENUM ('explicit', 'default');
CREATE TYPE staleness_state AS ENUM ('fresh', 'stale');
CREATE TYPE link_source AS ENUM ('manual', 'auto');
CREATE TYPE link_kind AS ENUM ('swagger', 'grafana', 'kibana', 'readme', 'repo', 'other');
CREATE TYPE log_system AS ENUM ('logback', 'loki', 'elk', 'manual');
CREATE TYPE broker_resource_kind AS ENUM ('queue', 'topic');
CREATE TYPE integration_kind AS ENUM ('http', 'grpc', 'broker', 'db');
CREATE TYPE sync_mode AS ENUM ('sync', 'async');
CREATE TYPE confidence_level AS ENUM ('high', 'medium', 'low');
CREATE TYPE node_kind AS ENUM ('service', 'database', 'broker', 'stub');
CREATE TYPE contract_kind AS ENUM ('openapi', 'proto', 'asyncapi');
CREATE TYPE job_kind AS ENUM ('init', 'update', 'index', 'resolve', 'reanalyze', 'diagnose');
CREATE TYPE job_status AS ENUM (
  'batching', 'queued', 'running', 'waiting_llm', 'succeeded', 'failed', 'cancelled'
);
CREATE TYPE step_status AS ENUM ('pending', 'running', 'succeeded', 'failed', 'skipped');
CREATE TYPE step_code AS ENUM (
  'project_map', 'modules', 'api', 'integrations', 'documentation', 'chunks'
);
CREATE TYPE doc_change_source AS ENUM ('init', 'update', 'reanalyze', 'diagnose');
CREATE TYPE file_change_status AS ENUM ('added', 'modified', 'deleted', 'renamed');
CREATE TYPE triage_class AS ENUM ('cosmetic', 'local', 'structural', 'full_reanalysis');
CREATE TYPE dlq_status AS ENUM ('open', 'retried', 'discarded');
CREATE TYPE outbox_state AS ENUM ('pending', 'published', 'failed');
CREATE TYPE chunk_kind AS ENUM ('doc', 'code');
CREATE TYPE embedding_source AS ENUM ('bge_m3', 'det_v1');
CREATE TYPE fingerprint_kind AS ENUM ('http_host', 'grpc_service', 'topic', 'db');

CREATE TABLE organization (
  id uuid PRIMARY KEY,
  slug text NOT NULL UNIQUE,
  name text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT organization_slug_chk CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$')
);

CREATE TABLE tenant (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id uuid NOT NULL REFERENCES organization (id),
  name text NOT NULL,
  deploy_token_ciphertext text,
  deploy_token_key_version integer,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz,
  CONSTRAINT tenant_name_chk CHECK (char_length(name) BETWEEN 1 AND 120),
  CONSTRAINT tenant_token_pair_chk CHECK (
    (deploy_token_ciphertext IS NULL AND deploy_token_key_version IS NULL)
    OR (deploy_token_ciphertext IS NOT NULL AND deploy_token_key_version IS NOT NULL)
  )
);

CREATE TRIGGER tenant_set_updated_at
BEFORE UPDATE ON tenant
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE service (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id uuid NOT NULL REFERENCES tenant (id),
  name text NOT NULL,
  team text NOT NULL DEFAULT '',
  description text NOT NULL DEFAULT '',
  repo_url text NOT NULL,
  repo_path text NOT NULL DEFAULT '',
  target_branch text NOT NULL DEFAULT '',
  target_branch_source branch_source NOT NULL DEFAULT 'default',
  archived boolean NOT NULL DEFAULT false,
  archived_known boolean NOT NULL DEFAULT false,
  last_commit_at timestamptz,
  last_documented_sha text,
  last_documented_at timestamptz,
  staleness staleness_state NOT NULL DEFAULT 'fresh',
  staleness_reason text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz,
  CONSTRAINT service_name_chk CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
  CONSTRAINT service_repo_url_chk CHECK (
    (
      repo_url ~ '^https://[^[:space:]]+$'
      OR repo_url ~ '^file:///demo/[A-Za-z0-9._/-]+$'
    )
    AND repo_url !~ '\.\.'
  ),
  CONSTRAINT service_repo_path_chk CHECK (repo_path !~ '^\./' AND repo_path !~ '\.\.'),
  CONSTRAINT service_sha_chk CHECK (
    last_documented_sha IS NULL OR last_documented_sha ~ '^[0-9a-f]{40}$'
  ),
  CONSTRAINT service_branch_source_chk CHECK (
    (
      target_branch_source = 'explicit'
      AND char_length(target_branch) BETWEEN 1 AND 250
      AND target_branch ~ '^[A-Za-z0-9._/-]+$'
      AND target_branch !~ '\.\.'
    )
    OR (
      target_branch_source = 'default'
      AND (
        target_branch = ''
        OR (
          char_length(target_branch) BETWEEN 1 AND 250
          AND target_branch ~ '^[A-Za-z0-9._/-]+$'
          AND target_branch !~ '\.\.'
        )
      )
    )
  ),
  CONSTRAINT service_staleness_chk CHECK (
    (staleness = 'fresh' AND staleness_reason IS NULL)
    OR (staleness = 'stale' AND staleness_reason IN ('archived', 'no_commits'))
  )
);

CREATE TRIGGER service_set_updated_at
BEFORE UPDATE ON service
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE UNIQUE INDEX tenant_name_active_uidx
  ON tenant (org_id, name)
  WHERE deleted_at IS NULL;

CREATE INDEX service_tenant_active_idx
  ON service (tenant_id)
  WHERE deleted_at IS NULL;

CREATE UNIQUE INDEX service_name_active_uidx
  ON service (tenant_id, name)
  WHERE deleted_at IS NULL;

CREATE UNIQUE INDEX service_id_tenant_uidx
  ON service (id, tenant_id);

CREATE TABLE service_alias (
  service_id uuid NOT NULL,
  tenant_id uuid NOT NULL,
  alias text NOT NULL,
  PRIMARY KEY (service_id, alias),
  CONSTRAINT service_alias_tenant_unique UNIQUE (tenant_id, alias),
  CONSTRAINT service_alias_chk CHECK (alias ~ '^[a-z0-9][a-z0-9._-]{0,62}$'),
  CONSTRAINT service_alias_service_fk FOREIGN KEY (service_id, tenant_id)
    REFERENCES service (id, tenant_id) ON DELETE CASCADE
);

CREATE TABLE service_stack (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  name text NOT NULL,
  version text NOT NULL DEFAULT '',
  UNIQUE (service_id, name)
);

CREATE TABLE service_database (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  engine text NOT NULL,
  name text NOT NULL,
  description text NOT NULL DEFAULT '',
  UNIQUE (service_id, engine, name)
);

CREATE TABLE service_broker_resource (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  kind broker_resource_kind NOT NULL,
  name text NOT NULL,
  description text NOT NULL DEFAULT '',
  UNIQUE (service_id, kind, name)
);

CREATE TABLE service_log_group (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  source link_source NOT NULL,
  system log_system NOT NULL,
  selector text NOT NULL,
  description text NOT NULL DEFAULT '',
  UNIQUE (service_id, source, system, selector)
);

CREATE TABLE service_link (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  source link_source NOT NULL,
  kind link_kind NOT NULL,
  title text NOT NULL,
  url text NOT NULL,
  CONSTRAINT service_link_url_chk CHECK (url ~ '^https?://')
);

CREATE UNIQUE INDEX service_link_manual_unique
  ON service_link (service_id, url)
  WHERE source = 'manual';

CREATE TABLE service_key_env (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  source link_source NOT NULL,
  name text NOT NULL,
  description text NOT NULL DEFAULT '',
  CONSTRAINT service_key_env_name_chk CHECK (name ~ '^[A-Z][A-Z0-9_]{0,63}$'),
  UNIQUE (service_id, name)
);

CREATE TABLE fingerprint (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  kind fingerprint_kind NOT NULL,
  value text NOT NULL,
  UNIQUE (service_id, kind, value)
);

CREATE INDEX fingerprint_lookup_idx ON fingerprint (kind, value);

CREATE TABLE doc_section (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  slug text NOT NULL,
  title text NOT NULL,
  body_md text NOT NULL,
  body_hash text NOT NULL,
  commit_sha text,
  parent_slug text,
  position integer NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (service_id, slug),
  CONSTRAINT doc_section_slug_chk CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,80}$'),
  CONSTRAINT doc_section_body_len_chk CHECK (char_length(body_md) <= 20000),
  CONSTRAINT doc_section_hash_chk CHECK (body_hash ~ '^[0-9a-f]{64}$')
);

CREATE INDEX doc_section_parent_idx ON doc_section (service_id, parent_slug);

CREATE TRIGGER doc_section_set_updated_at
BEFORE UPDATE ON doc_section
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE doc_section_version (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  section_id uuid NOT NULL REFERENCES doc_section (id) ON DELETE CASCADE,
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  slug text NOT NULL,
  title text NOT NULL,
  body_md text NOT NULL,
  body_hash text NOT NULL,
  commit_sha text,
  source doc_change_source NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX doc_section_version_sha_idx
  ON doc_section_version (service_id, commit_sha, created_at DESC);

CREATE TABLE source_ref (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  section_id uuid NOT NULL REFERENCES doc_section (id) ON DELETE CASCADE,
  path text NOT NULL,
  start_line integer NOT NULL,
  end_line integer NOT NULL,
  CONSTRAINT source_ref_lines_chk CHECK (start_line >= 1 AND end_line >= start_line)
);

CREATE INDEX source_ref_path_idx ON source_ref (section_id, path);

CREATE TABLE api_contract (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  kind contract_kind NOT NULL,
  name text NOT NULL,
  spec jsonb NOT NULL,
  commit_sha text,
  UNIQUE (service_id, kind, name)
);

CREATE TABLE api_operation (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  contract_id uuid REFERENCES api_contract (id) ON DELETE SET NULL,
  kind contract_kind NOT NULL,
  method text NOT NULL,
  path_or_name text NOT NULL,
  summary text NOT NULL DEFAULT '',
  code_path text,
  code_start integer,
  code_end integer,
  UNIQUE (service_id, kind, method, path_or_name),
  CONSTRAINT api_operation_lines_chk CHECK (
    (code_start IS NULL AND code_end IS NULL)
    OR (code_start >= 1 AND code_end >= code_start)
  )
);

CREATE TABLE graph_node (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  kind node_kind NOT NULL,
  service_id uuid REFERENCES service (id) ON DELETE CASCADE,
  tenant_id uuid REFERENCES tenant (id),
  owner_service_id uuid REFERENCES service (id) ON DELETE CASCADE,
  label text NOT NULL,
  stub_key text,
  ambiguous boolean NOT NULL DEFAULT false,
  stale boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT graph_node_service_kind_chk CHECK (
    (kind = 'service' AND service_id IS NOT NULL)
    OR (kind = 'stub' AND service_id IS NULL AND stub_key IS NOT NULL)
    OR (kind IN ('database', 'broker') AND owner_service_id IS NOT NULL)
  ),
  CONSTRAINT graph_node_tenant_chk CHECK (
    (kind = 'stub' AND tenant_id IS NULL)
    OR (kind <> 'stub' AND tenant_id IS NOT NULL)
  ),
  CONSTRAINT graph_node_ambiguous_chk CHECK (
    ambiguous = false OR kind = 'stub'
  )
);

CREATE UNIQUE INDEX graph_node_service_uidx
  ON graph_node (service_id)
  WHERE kind = 'service';

CREATE UNIQUE INDEX graph_node_stub_uidx
  ON graph_node (stub_key)
  WHERE kind = 'stub';

CREATE TABLE graph_node_candidate (
  node_id uuid NOT NULL REFERENCES graph_node (id) ON DELETE CASCADE,
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  PRIMARY KEY (node_id, service_id)
);

CREATE TABLE integration (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  source_service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  target_service_id uuid REFERENCES service (id) ON DELETE SET NULL,
  target_node_id uuid REFERENCES graph_node (id) ON DELETE SET NULL,
  kind integration_kind NOT NULL,
  sync_mode sync_mode NOT NULL,
  method text NOT NULL DEFAULT '',
  endpoint text NOT NULL DEFAULT '',
  description_ru text NOT NULL DEFAULT '',
  contract_kind contract_kind,
  contract_ref text,
  code_path text,
  code_start integer,
  code_end integer,
  confidence confidence_level NOT NULL,
  confidence_reason text NOT NULL DEFAULT '',
  fingerprint text NOT NULL DEFAULT '',
  target_alias text NOT NULL DEFAULT '',
  broker_protocol text,
  direction text NOT NULL DEFAULT 'out',
  api_style text,
  peer_confirmed boolean NOT NULL DEFAULT false,
  commit_sha text,
  active boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT integration_lines_chk CHECK (
    (code_start IS NULL AND code_end IS NULL)
    OR (code_start >= 1 AND code_end >= code_start)
  ),
  CONSTRAINT integration_contract_chk CHECK (
    (contract_kind IS NULL AND contract_ref IS NULL)
    OR (contract_kind IS NOT NULL AND contract_ref IS NOT NULL AND contract_ref <> '')
  ),
  CONSTRAINT integration_broker_protocol_chk CHECK (
    (kind = 'broker' AND broker_protocol IN ('kafka', 'rabbitmq', 'other'))
    OR (kind <> 'broker' AND broker_protocol IS NULL)
  ),
  CONSTRAINT integration_direction_chk CHECK (
    (kind = 'broker' AND direction IN ('out', 'in'))
    OR (kind <> 'broker' AND direction = 'out')
  ),
  CONSTRAINT integration_api_style_chk CHECK (
    (kind = 'http' AND (api_style IS NULL OR api_style IN ('graphql', 'websocket')))
    OR (kind <> 'http' AND api_style IS NULL)
  )
);

CREATE TRIGGER integration_set_updated_at
BEFORE UPDATE ON integration
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE INDEX integration_source_idx ON integration (source_service_id) WHERE active;
CREATE INDEX integration_target_idx ON integration (target_service_id) WHERE active;
CREATE INDEX integration_fingerprint_idx ON integration (fingerprint) WHERE active AND fingerprint <> '';

CREATE TABLE doc_chunk (
  id uuid PRIMARY KEY,
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  kind chunk_kind NOT NULL,
  section_id uuid REFERENCES doc_section (id) ON DELETE CASCADE,
  ordinal integer NOT NULL DEFAULT 0,
  path text NOT NULL DEFAULT '',
  start_line integer,
  end_line integer,
  stable_key text NOT NULL,
  text text NOT NULL,
  content_hash text NOT NULL,
  commit_sha text,
  embedding_source embedding_source NOT NULL,
  active boolean NOT NULL DEFAULT true,
  UNIQUE (service_id, kind, stable_key),
  CONSTRAINT doc_chunk_hash_chk CHECK (content_hash ~ '^[0-9a-f]{64}$'),
  CONSTRAINT doc_chunk_text_len_chk CHECK (char_length(text) <= 4000),
  CONSTRAINT doc_chunk_shape_chk CHECK (
    (
      kind = 'doc'
      AND section_id IS NOT NULL
      AND path = ''
      AND start_line IS NULL
      AND end_line IS NULL
    )
    OR (
      kind = 'code'
      AND section_id IS NULL
      AND path <> ''
      AND start_line >= 1
      AND end_line >= start_line
    )
  )
);

CREATE INDEX doc_chunk_service_active_idx ON doc_chunk (service_id) WHERE active;

CREATE TABLE job (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  kind job_kind NOT NULL,
  status job_status NOT NULL,
  base_sha text,
  head_sha text,
  force_full_reanalysis boolean NOT NULL DEFAULT false,
  rerun_requested boolean NOT NULL DEFAULT false,
  diff_gzip bytea,
  triage triage_class,
  error_code text,
  error_message text,
  attempt integer NOT NULL DEFAULT 1,
  heartbeat_at timestamptz,
  last_input_at timestamptz,
  llm_request_id uuid,
  token_usage integer NOT NULL DEFAULT 0,
  diagnose_report jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  started_at timestamptz,
  finished_at timestamptz,
  CONSTRAINT job_attempt_chk CHECK (attempt >= 1 AND attempt <= 5),
  CONSTRAINT job_sha_chk CHECK (
    (head_sha IS NULL OR head_sha ~ '^[0-9a-f]{40}$')
    AND (base_sha IS NULL OR base_sha ~ '^[0-9a-f]{40}$')
  ),
  CONSTRAINT job_diff_gzip_chk CHECK (
    diff_gzip IS NULL OR octet_length(diff_gzip) <= 1048576
  )
);

CREATE INDEX job_service_status_idx ON job (service_id, status, created_at DESC);

CREATE INDEX job_batching_window_idx
  ON job (last_input_at)
  WHERE kind = 'update' AND status = 'batching';

CREATE UNIQUE INDEX job_one_active_kind
  ON job (service_id, kind)
  WHERE status IN ('queued', 'running', 'waiting_llm') AND kind <> 'update';

CREATE UNIQUE INDEX job_one_batching_update
  ON job (service_id)
  WHERE kind = 'update' AND status = 'batching';

CREATE UNIQUE INDEX job_one_active_update
  ON job (service_id)
  WHERE kind = 'update' AND status IN ('queued', 'running', 'waiting_llm');

CREATE TABLE job_commit (
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  sha text NOT NULL,
  job_id uuid NOT NULL REFERENCES job (id) ON DELETE CASCADE,
  position integer NOT NULL,
  received_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (service_id, sha),
  CONSTRAINT job_commit_sha_chk CHECK (sha ~ '^[0-9a-f]{40}$')
);

CREATE INDEX job_commit_job_idx ON job_commit (job_id, position);

CREATE TABLE job_file (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  job_id uuid NOT NULL REFERENCES job (id) ON DELETE CASCADE,
  path text NOT NULL,
  status file_change_status NOT NULL,
  old_path text,
  UNIQUE (job_id, path)
);

CREATE TABLE job_step (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  job_id uuid NOT NULL REFERENCES job (id) ON DELETE CASCADE,
  service_id uuid NOT NULL REFERENCES service (id) ON DELETE CASCADE,
  step_code step_code NOT NULL,
  status step_status NOT NULL DEFAULT 'pending',
  input_hash text,
  output jsonb,
  error_code text,
  error_message text,
  token_usage integer NOT NULL DEFAULT 0,
  started_at timestamptz,
  finished_at timestamptz,
  UNIQUE (job_id, step_code)
);

CREATE TABLE outbox (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  exchange text,
  routing_key text,
  sse_event text,
  expiration_ms integer,
  aggregate_type text NOT NULL,
  aggregate_id uuid NOT NULL,
  payload jsonb NOT NULL,
  tenant_id uuid,
  service_id uuid,
  state outbox_state NOT NULL DEFAULT 'pending',
  attempts integer NOT NULL DEFAULT 0,
  available_at timestamptz NOT NULL DEFAULT now(),
  created_at timestamptz NOT NULL DEFAULT now(),
  published_at timestamptz,
  CONSTRAINT outbox_shape_chk CHECK (
    (
      routing_key IS NOT NULL
      AND sse_event IS NULL
      AND exchange IN ('daas.jobs', 'daas.retry', 'daas.dlx')
    )
    OR (
      routing_key IS NULL
      AND sse_event IS NOT NULL
      AND exchange IS NULL
      AND expiration_ms IS NULL
      AND state = 'published'
    )
  ),
  CONSTRAINT outbox_routing_key_chk CHECK (
    routing_key IS NULL OR routing_key IN (
      'job.init', 'job.update', 'job.reanalyze', 'job.diagnose',
      'job.index', 'job.resolve', 'dlq.job'
    )
  ),
  CONSTRAINT outbox_sse_event_chk CHECK (
    sse_event IS NULL OR sse_event IN (
      'job.queued', 'job.started', 'job.step.completed', 'job.waiting_llm',
      'job.succeeded', 'job.failed', 'doc.section.updated', 'graph.changed',
      'index.completed', 'resolver.stub.replaced'
    )
  ),
  CONSTRAINT outbox_expiration_chk CHECK (
    (exchange = 'daas.retry' AND expiration_ms IN (10000, 30000, 120000, 600000) AND routing_key <> 'dlq.job')
    OR (exchange = 'daas.dlx' AND routing_key = 'dlq.job' AND expiration_ms IS NULL)
    OR (exchange = 'daas.jobs' AND expiration_ms IS NULL AND routing_key <> 'dlq.job')
    OR (exchange IS NULL AND expiration_ms IS NULL)
  ),
  CONSTRAINT outbox_attempts_chk CHECK (attempts >= 0 AND attempts <= 5)
);

CREATE INDEX outbox_pending_idx
  ON outbox (available_at, id)
  WHERE state = 'pending' AND routing_key IS NOT NULL;

CREATE INDEX outbox_sse_idx
  ON outbox (id)
  WHERE sse_event IS NOT NULL;

CREATE TABLE consumer_inbox (
  consumer text NOT NULL,
  message_id text NOT NULL,
  processed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (consumer, message_id)
);

CREATE TABLE dlq_message (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  queue_name text NOT NULL,
  routing_key text NOT NULL,
  payload jsonb NOT NULL,
  error_message text NOT NULL,
  attempts integer NOT NULL,
  job_id uuid REFERENCES job (id) ON DELETE SET NULL,
  status dlq_status NOT NULL DEFAULT 'open',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TRIGGER dlq_message_set_updated_at
BEFORE UPDATE ON dlq_message
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE INDEX dlq_open_idx ON dlq_message (created_at DESC) WHERE status = 'open';

CREATE OR REPLACE FUNCTION reject_analyzer_manual_edit()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  IF current_user = 'daas_analyzer' AND TG_OP = 'INSERT' AND NEW.source IS DISTINCT FROM 'auto' THEN
    RAISE EXCEPTION 'analyzer inserts only auto rows' USING ERRCODE = '42501';
  END IF;
  IF current_user = 'daas_analyzer' AND TG_OP = 'DELETE' AND OLD.source = 'manual' THEN
    RAISE EXCEPTION 'analyzer cannot delete manual row' USING ERRCODE = '42501';
  END IF;
  IF current_user = 'daas_analyzer' AND TG_OP = 'UPDATE' AND OLD.source = 'manual' THEN
    RAISE EXCEPTION 'analyzer cannot update manual row' USING ERRCODE = '42501';
  END IF;
  IF TG_OP = 'DELETE' THEN
    RETURN OLD;
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER service_link_protect_manual
BEFORE INSERT OR UPDATE OR DELETE ON service_link
FOR EACH ROW EXECUTE FUNCTION reject_analyzer_manual_edit();

CREATE TRIGGER service_log_group_protect_manual
BEFORE INSERT OR UPDATE OR DELETE ON service_log_group
FOR EACH ROW EXECUTE FUNCTION reject_analyzer_manual_edit();

CREATE TRIGGER service_key_env_protect_manual
BEFORE INSERT OR UPDATE OR DELETE ON service_key_env
FOR EACH ROW EXECUTE FUNCTION reject_analyzer_manual_edit();

CREATE OR REPLACE FUNCTION reject_analyzer_job_insert()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  IF current_user = 'daas_analyzer' AND NEW.kind NOT IN ('index', 'resolve') THEN
    RAISE EXCEPTION 'analyzer inserts only index and resolve jobs' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER job_analyzer_insert
BEFORE INSERT ON job
FOR EACH ROW EXECUTE FUNCTION reject_analyzer_job_insert();

CREATE OR REPLACE FUNCTION notify_outbox()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  IF NEW.routing_key IS NOT NULL THEN
    PERFORM pg_notify('outbox', NEW.id::text);
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER outbox_notify
AFTER INSERT ON outbox
FOR EACH ROW EXECUTE FUNCTION notify_outbox();

CREATE OR REPLACE FUNCTION reject_analyzer_tenant_secrets()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  IF current_user = 'daas_analyzer' AND (
    NEW.deploy_token_ciphertext IS DISTINCT FROM OLD.deploy_token_ciphertext
    OR NEW.deploy_token_key_version IS DISTINCT FROM OLD.deploy_token_key_version
    OR NEW.name IS DISTINCT FROM OLD.name
    OR NEW.deleted_at IS DISTINCT FROM OLD.deleted_at
  ) THEN
    RAISE EXCEPTION 'analyzer cannot edit tenant secrets or name' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER tenant_protect_secrets
BEFORE UPDATE ON tenant
FOR EACH ROW EXECUTE FUNCTION reject_analyzer_tenant_secrets();

INSERT INTO organization (id, slug, name)
VALUES (
  '00000000-0000-4000-8000-000000000001',
  'default',
  'Default'
);

-- Роли создаёт compose до миграции. GRANT ниже выполняется, когда роли уже есть.
-- CI создаёт роли без пароля перед этим файлом. CREATE ROLE внутрь транзакции не кладётся.

REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO daas_core, daas_analyzer;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO daas_core;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO daas_core;

GRANT SELECT ON
  organization, tenant, service, service_alias, service_stack, service_database,
  service_broker_resource, service_log_group, service_link, service_key_env,
  fingerprint, doc_section, doc_section_version, source_ref, api_contract,
  api_operation, graph_node, graph_node_candidate, integration, doc_chunk, job, job_commit, job_file,
  job_step, outbox, consumer_inbox
TO daas_analyzer;

GRANT INSERT, UPDATE, DELETE ON
  service_stack, service_database, service_broker_resource, service_log_group,
  service_link, service_key_env, fingerprint, doc_section, doc_section_version,
  source_ref, api_contract, api_operation, graph_node, graph_node_candidate, integration, doc_chunk,
  job_step
TO daas_analyzer;

GRANT INSERT ON job, outbox, consumer_inbox TO daas_analyzer;

GRANT UPDATE (
  target_branch, archived, archived_known, last_commit_at, last_documented_sha,
  last_documented_at, staleness, staleness_reason, description, updated_at
) ON service TO daas_analyzer;

GRANT UPDATE (
  status, heartbeat_at, error_code, error_message, token_usage, triage,
  llm_request_id, started_at, finished_at, diagnose_report, rerun_requested,
  attempt
) ON job TO daas_analyzer;

