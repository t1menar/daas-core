-- Откат схемы 000001.
-- Таблицы снимаются в порядке, обратном внешним ключам, затем функции и enum.
-- Файл нужен инструменту миграций и не вызывается на стенде с данными.

DROP TABLE consumer_inbox;
DROP TABLE outbox;
DROP TABLE dlq_message;
DROP TABLE job_step;
DROP TABLE job_file;
DROP TABLE job_commit;
DROP TABLE job;
DROP TABLE doc_chunk;
DROP TABLE integration;
DROP TABLE graph_node_candidate;
DROP TABLE graph_node;
DROP TABLE api_operation;
DROP TABLE api_contract;
DROP TABLE source_ref;
DROP TABLE doc_section_version;
DROP TABLE doc_section;
DROP TABLE fingerprint;
DROP TABLE service_key_env;
DROP TABLE service_link;
DROP TABLE service_log_group;
DROP TABLE service_broker_resource;
DROP TABLE service_database;
DROP TABLE service_stack;
DROP TABLE service_alias;
DROP TABLE service;
DROP TABLE tenant;
DROP TABLE organization;

DROP FUNCTION set_updated_at();
DROP FUNCTION reject_analyzer_manual_edit();
DROP FUNCTION reject_analyzer_job_insert();
DROP FUNCTION notify_outbox();
DROP FUNCTION reject_analyzer_tenant_secrets();

DROP TYPE branch_source;
DROP TYPE staleness_state;
DROP TYPE link_source;
DROP TYPE link_kind;
DROP TYPE log_system;
DROP TYPE broker_resource_kind;
DROP TYPE integration_kind;
DROP TYPE sync_mode;
DROP TYPE confidence_level;
DROP TYPE node_kind;
DROP TYPE contract_kind;
DROP TYPE job_kind;
DROP TYPE job_status;
DROP TYPE step_status;
DROP TYPE step_code;
DROP TYPE doc_change_source;
DROP TYPE file_change_status;
DROP TYPE triage_class;
DROP TYPE dlq_status;
DROP TYPE outbox_state;
DROP TYPE chunk_kind;
DROP TYPE embedding_source;
DROP TYPE fingerprint_kind;
