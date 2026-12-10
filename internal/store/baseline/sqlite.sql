CREATE TABLE "address_diagnostic_rows" ("report_id" text not null, "address_id" text not null references "service_addresses" ("id") on delete cascade, "location" text not null, "name" text not null, "url" text not null, "revision" integer not null, "created_at" bigint not null, "checked_at" bigint, "result_json" text, constraint "address_diagnostic_key" primary key ("report_id", "location"));
CREATE TABLE "address_probe_alert_events" ("id" text primary key, "address_id" text not null references "service_addresses" ("id") on delete cascade, "revision" integer not null, "kind" text not null, "level" text not null, "checked_at" bigint not null, "address_name" text not null, "location_name" text not null, "http_status" integer, "failure_kind" text, "first_failure_at" bigint, "certificate_expires_at" bigint, constraint "address_probe_transition_once" unique ("address_id", "revision", "checked_at", "kind"));
CREATE TABLE "address_probe_alert_receipts" ("id" text primary key, "event_id" text not null references "address_probe_alert_events" ("id") on delete cascade, "user_id" text not null references "users" ("id") on delete cascade, "read_at" bigint, "created_at" bigint not null, constraint "address_probe_receipt_once" unique ("event_id", "user_id"));
CREATE TABLE "address_probe_alert_state" ("address_id" text primary key references "service_addresses" ("id") on delete cascade, "revision" integer not null, "checked_at" bigint, "failures" integer not null, "first_failure_at" bigint, "notified_failure_at" bigint, "notified_cert_expiry" bigint);
CREATE TABLE "address_probe_guard" ("id" integer primary key, "next_prune_at" bigint not null);
INSERT INTO "address_probe_guard" VALUES(1,0);
CREATE TABLE "address_probe_samples" ("id" text primary key, "address_id" text not null references "service_addresses" ("id") on delete cascade, "revision" integer not null, "checked_at" bigint not null, "sample_json" text not null);
CREATE TABLE "address_probe_slots" ("slot" integer primary key, "address_id" text, "server_id" text, "lease" text, "lease_until" bigint not null);
INSERT INTO "address_probe_slots" VALUES(1,NULL,NULL,NULL,0);
INSERT INTO "address_probe_slots" VALUES(2,NULL,NULL,NULL,0);
INSERT INTO "address_probe_slots" VALUES(3,NULL,NULL,NULL,0);
INSERT INTO "address_probe_slots" VALUES(4,NULL,NULL,NULL,0);
CREATE TABLE "address_probes" ("address_id" text primary key references "service_addresses" ("id") on delete cascade, "revision" integer not null, "enabled" integer not null, "server_id" text references "servers" ("id"), "interval_seconds" integer not null, "failure_threshold" integer not null, "certificate_days" integer not null, "next_at" bigint not null, "lease" text, "lease_until" bigint not null, "current_json" text);
CREATE TABLE "ai_action_proposals" ("id" text not null primary key, "created_by" text not null references "users" ("id") on delete restrict, "action_type" text not null, "payload_json" text not null, "preview_json" text not null, "risk_level" text not null, "policy_snapshot_json" text, "status" text default 'PENDING' not null, "expires_at" bigint not null, "confirmed_by" text references "users" ("id") on delete restrict, "confirmed_at" bigint, "task_id" text references "tasks" ("id") on delete restrict, "created_at" bigint not null, "conversation_id" text references "ai_conversations" ("id"));
CREATE TABLE "ai_conversations" ("id" text not null primary key, "user_id" text not null references "users" ("id") on delete restrict, "title" text not null, "project_id" text references "projects" ("id") on delete restrict, "created_at" bigint not null, "updated_at" bigint not null, "permission_mode" text default 'READ_ONLY' not null, "resources_json" text default '[]' not null);
CREATE TABLE "ai_failure_incidents" ("task_id" text not null primary key references "tasks" ("id") on delete cascade, "service_id" text not null, "environment_id" text not null, "revision" text not null, "status" text not null, "summary" text not null, "findings_json" text default '[]' not null, "proposal_id" text, "repair_task_id" text, "created_at" bigint not null, "updated_at" bigint not null, constraint "ai_failure_incidents_uq_0" unique ("proposal_id"), constraint "ai_failure_incidents_uq_1" unique ("repair_task_id"));
CREATE TABLE "ai_failure_settings" ("service_id" text not null references "services" ("id") on delete cascade, "environment_id" text not null references "environments" ("id") on delete cascade, "enabled" integer not null, "component" text, "revision" text not null, constraint "ai_failure_settings_pk" primary key ("service_id", "environment_id"));
CREATE TABLE "ai_messages" ("id" text not null primary key, "conversation_id" text not null references "ai_conversations" ("id") on delete restrict, "role" text not null, "content_json" text not null, "tool_call_json" text, "created_at" bigint not null);
CREATE TABLE "ai_permission_policies" ("id" text not null primary key, "scope_type" text not null, "scope_key" text not null, "project_id" text references "projects" ("id") on delete restrict, "mode" text default 'CONFIRM' not null, "scope_json" text default '{}' not null, "created_at" bigint not null, "updated_at" bigint not null, constraint "ai_permission_policies_uq_0" unique ("scope_key"), constraint "ai_permission_policies_ck_0" check (mode IN ('READ_ONLY', 'CONFIRM', 'FULL_CONTROL')), constraint "ai_permission_policies_ck_1" check ((scope_type = 'SYSTEM' AND scope_key = 'system' AND project_id IS NULL) OR (scope_type = 'PROJECT' AND project_id IS NOT NULL AND scope_key = 'project:' || project_id)));
CREATE TABLE "ai_policy_rules" ("id" text not null primary key, "policy_id" text not null references "ai_permission_policies" ("id") on delete restrict, "action_category" text not null, "effect" text not null, "target_type" text default 'ANY' not null, "target_id" text, "conditions_json" text default '{}' not null, "created_at" bigint not null, constraint "ai_policy_rules_ck_0" check (effect IN ('ALLOW', 'DENY', 'REQUIRE_CONFIRM')));
CREATE TABLE "ai_providers" ("id" text not null primary key, "name" text not null, "base_url" text not null, "model" text not null, "credential_id" text references "credentials" ("id") on delete restrict, "timeout_seconds" integer default 60 not null, "enabled" integer default 1 not null, "created_at" bigint not null, constraint "ai_providers_ck_0" check (enabled IN (0, 1)));
CREATE TABLE "artifact_cleanup_items" ("job_id" text not null references "artifact_cleanup_jobs" ("id") on delete cascade, "instance_id" text not null references "artifacts" ("id") on delete restrict, "artifact_id" text not null, "group_key" text not null, "action" text not null, "status" text not null, "attempts" integer default 0 not null, "cycle_attempts" integer default 0 not null, "reason" text, "available_at" bigint, "lease_id" text, "lease_until" bigint, "updated_at" bigint not null, constraint "artifact_cleanup_items_pk" primary key ("job_id", "instance_id"), constraint "artifact_cleanup_items_ck_0" check (action in ('REMOVE', 'DETACH')), constraint "artifact_cleanup_items_ck_1" check (status in ('PENDING', 'RUNNING', 'RETRY', 'DELETED', 'RETAINED')));
CREATE TABLE "artifact_cleanup_jobs" ("id" text not null primary key, "request_key" text not null, "request_hash" text not null, "requested_by" text, "authorized_by" text, "created_at" bigint not null, constraint "artifact_cleanup_jobs_uq_0" unique ("request_key"));
CREATE TABLE "artifact_sources" ("artifact_id" text not null references "artifacts" ("id") on delete cascade, "position" integer not null, "repository_id" text not null, "commit_sha" text not null, "git_ref" text, "commit_subject" text, "workspace_run_id" text, "workspace_node_run_id" text, "path" text, constraint "artifact_sources_pk" primary key ("artifact_id", "position"));
CREATE TABLE "artifacts" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete restrict, "service_id" text not null references "services" ("id") on delete restrict, "pipeline_run_id" text references "pipeline_runs" ("id") on delete restrict, "artifact_type" text not null, "storage_type" text not null, "storage_key" text not null, "server_id" text references "servers" ("id") on delete restrict, "registry_id" text references "registries" ("id") on delete restrict, "image_repository" text, "image_tag" text, "image_digest" text, "checksum" text, "size_bytes" bigint, "source_commit" text, "created_at" bigint not null, "archive_key" text, "compose_yaml" text, "compose_checksum" text, "pinned_at" bigint, "pruned_at" bigint, "archive_deleted_at" bigint, "archive_image_id" text, "archive_image_platform" text, "artifact_name" text, "artifact_kind" text, "graph_run_id" text, "graph_node_run_id" text, "source_manifest" integer, "logical_artifact_id" text, "physical_json" text, "physical_key" text, "temporary_root_id" text, "environment_set_id" text, "verification_status" text, "verification_reason" text, "verified_by" text, "verified_at" bigint, "lifecycle_state" text default 'ACTIVE' not null, "artifact_definition_id" text references "project_artifact_definitions" ("id") on delete restrict, "compose_artifact_id" text, "built_image_id" text, "built_image_platform" text, "image_build_recipe" text, "rebuilt_from_artifact_id" text, "rebuilt_from_image_id" text, "rebuilt_from_server_id" text);
CREATE TABLE "audit_logs" ("id" text not null primary key, "actor_type" text not null, "user_id" text references "users" ("id") on delete restrict, "action" text not null, "resource_type" text not null, "resource_id" text, "request_id" text, "details_json" text default '{}' not null, "created_at" bigint not null);
CREATE TABLE "auth_sessions" ("id" text not null primary key, "user_id" text not null references "users" ("id") on delete restrict, "token_hash" text not null, "expires_at" bigint not null, "revoked_at" bigint, "created_at" bigint not null, constraint "auth_sessions_uq_0" unique ("token_hash"));
CREATE TABLE "command_template_versions" ("id" text primary key, "template_id" text not null references "command_templates" ("id"), "version" integer not null check (version >= 1), "name" text not null, "description" text not null, "command_text" text not null, "variables_schema_json" text not null, "timeout_seconds" integer not null, "created_by" text not null references "users" ("id"), "created_at" bigint not null, constraint "command_template_version_unique" unique ("template_id", "version"));
CREATE TABLE "command_templates" ("id" text not null primary key, "name" text not null, "description" text default '' not null, "command_text" text not null, "shell_type" text default 'sh' not null, "variables_schema_json" text default '{}' not null, "risk_level" text default 'UNKNOWN' not null, "timeout_seconds" integer default 300 not null, "created_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, "current_version" integer default 1 not null check (current_version >= 1), "enabled" integer default 1 not null check (enabled in (0, 1)));
CREATE TABLE "config_file_changes" ("id" text primary key, "task_id" text not null references "tasks" ("id") on delete cascade, "preview_id" text not null references "config_file_previews" ("id"), "server_id" text not null, "restore_of" text, "result" text, "restore_task_id" text, constraint "config_file_change_target" unique ("task_id", "server_id"));
CREATE TABLE "config_file_previews" ("id" text primary key, "owner_id" text not null, "created_at" bigint not null, "expires_at" bigint not null, "path" text not null, "sensitive" integer not null, "validation" text not null, "group_id" text, "reference_server_id" text, "source_digest" text not null, "encrypted_source" text, "targets_json" text not null, "task_id" text unique);
CREATE TABLE "configuration_baselines" ("group_id" text not null references "server_groups" ("id") on delete cascade, "version" integer not null, "current_version" integer not null, "baseline_json" text not null, "interval_minutes" integer, "next_at" bigint, constraint "configuration_baseline_versions" primary key ("group_id", "version"));
CREATE TABLE "configuration_field_comparisons" ("scope_id" text not null, "server_id" text not null, "reference_key" text not null, "field" text not null, "sampled_at" bigint not null, "matches" integer not null, constraint "configuration_field_comparison" primary key ("scope_id", "server_id", "reference_key", "field", "sampled_at"));
CREATE TABLE "configuration_host_readings" ("scope_id" text not null, "server_id" text not null, "field" text not null, "sampled_at" bigint not null, "value" text not null, constraint "configuration_host_reading" primary key ("scope_id", "server_id", "field", "sampled_at"));
CREATE TABLE "configuration_inspections" ("id" text primary key, "group_id" text, "created_at" bigint not null, "summary_json" text not null, "report_json" text not null);
CREATE TABLE "configuration_probe_guard" ("id" integer primary key);
INSERT INTO "configuration_probe_guard" VALUES(1);
CREATE TABLE "configuration_probe_hosts" ("server_id" text primary key references "servers" ("id") on delete cascade, "lease" text, "lease_until" bigint not null, "identity_key" text not null, "result_lease" text, "result_identity" text, "completed_at" bigint, "sample_json" text);
CREATE TABLE "configuration_schedule_guard" ("id" integer primary key, "owner" text, "expires_at" bigint not null);
INSERT INTO "configuration_schedule_guard" VALUES(1,NULL,0);
CREATE TABLE "container_recreations" ("id" text primary key, "server_id" text not null references "servers" ("id") on delete cascade, "actor_id" text not null, "engine_id" text not null, "container_id" text not null, "candidate_id" text, "summary_json" text not null, "fingerprint" text not null, "status" text not null, "step" text not null, "cutover" integer not null, "lease" text, "message" text not null, "created_at" bigint not null, "updated_at" bigint not null);
CREATE TABLE "credential_usage_checks" ("credential_id" text not null references "credentials" ("id") on delete cascade, "consumer" text not null, "stamp" text not null, "status" text not null, "checked_at" bigint not null, constraint "credential_usage_check_key" primary key ("credential_id", "consumer"));
CREATE TABLE "credentials" ("id" text not null primary key, "name" text not null, "type" text not null, "ciphertext" text not null, "nonce" text not null, "auth_tag" text not null, "key_version" text default 'v1' not null, "metadata_json" text default '{}' not null, "status" text default 'ACTIVE' not null, "created_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, "updated_at" bigint not null, constraint "credentials_ck_0" check (status IN ('ACTIVE', 'DISABLED')));
CREATE TABLE "deployment_records" ("id" text not null primary key, "pipeline_run_id" text not null references "pipeline_runs" ("id") on delete restrict, "artifact_id" text references "artifacts" ("id") on delete restrict, "task_target_id" text not null references "task_targets" ("id") on delete restrict, "service_id" text not null references "services" ("id") on delete restrict, "environment_id" text not null references "environments" ("id") on delete restrict, "server_id" text references "servers" ("id") on delete restrict, "status" text not null, "release_version" text, "deploy_path" text, "health_status" text, "previous_deployment_id" text references "deployment_records" ("id") on delete restrict, "started_at" bigint, "finished_at" bigint, "release_snapshot_json" text, "rollback_of_deployment_id" text, "activated_at" bigint, "compose_release_json" text, "release_scope_key" text, "release_path_key" text, "health_observed_at" bigint);
CREATE TABLE "deployment_target_servers" ("target_id" text not null references "deployment_targets" ("id") on delete cascade, "server_id" text not null references "servers" ("id") on delete cascade, "sort_order" integer default 0 not null, constraint "deployment_target_servers_pk" primary key ("target_id", "server_id"));
CREATE TABLE "deployment_targets" ("id" text not null primary key, "name" text not null, "description" text default '' not null, "strategy" text default 'PARALLEL' not null, "max_parallel" integer default 3 not null, "failure_policy" text default 'CONTINUE' not null, "created_at" bigint not null, "updated_at" bigint not null, constraint "deployment_targets_ck_0" check (strategy IN ('PARALLEL', 'SEQUENTIAL')), constraint "deployment_targets_ck_1" check (max_parallel >= 1 AND max_parallel <= 32), constraint "deployment_targets_ck_2" check (failure_policy IN ('STOP', 'CONTINUE')));
CREATE TABLE "docker_app_packages" ("id" text primary key, "name" text not null, "summary_json" text not null, "bytes" bigint not null, "created_at" bigint not null, "actor_id" text not null, "signature" text not null);
CREATE TABLE "docker_app_transfer_items" ("plan_id" text not null references "docker_app_transfers" ("id") on delete cascade, "kind" text not null, "name" text not null, "status" text not null, "detail" text not null, "updated_at" bigint not null, constraint "docker_app_item_key" primary key ("plan_id", "kind", "name"));
CREATE TABLE "docker_app_transfers" ("id" text primary key, "kind" text not null, "server_id" text not null, "engine_id" text not null, "endpoint" text not null, "actor_id" text not null, "package_id" text not null, "request_json" text not null, "fingerprint" text not null, "expires_at" bigint not null, "task_id" text);
CREATE TABLE "docker_fleet_batches" ("id" text primary key, "kind" text not null, "actor" text not null, "options" text not null, "created_at" bigint not null, "expires_at" bigint not null, "attempt" integer not null);
CREATE TABLE "docker_fleet_items" ("id" text primary key, "batch_id" text not null references "docker_fleet_batches" ("id") on delete cascade, "server_id" text not null, "name" text not null, "item_kind" text not null, "plan" text not null, "status" text not null, "message" text not null, "digest" text, "task_id" text, "attempt" integer not null, "observed_at" bigint not null);
CREATE TABLE "docker_fleet_pins" ("engine_id" text not null, "kind" text not null, "name" text not null, "actor" text not null, "created_at" bigint not null, constraint "fleet_pin_key" primary key ("engine_id", "kind", "name"));
CREATE TABLE "docker_mount_reports" ("id" text primary key, "server_id" text not null references "servers" ("id") on delete cascade, "server_name" text not null, "started_at" bigint not null, "finished_at" bigint, "status" text not null, "report_json" text);
CREATE TABLE "environment_variables" ("id" text not null primary key, "environment_id" text not null references "environments" ("id") on delete restrict, "key" text not null, "value_text" text, "credential_id" text references "credentials" ("id") on delete restrict, "is_secret" integer default 0 not null, "description" text default '' not null, "created_at" bigint default 1000000000000 not null, "updated_at" bigint default 1000000000000 not null, constraint "environment_variables_uq_0" unique ("environment_id", "key"), constraint "environment_variables_ck_0" check ((is_secret = 0 AND value_text IS NOT NULL AND credential_id IS NULL) OR (is_secret = 1 AND value_text IS NULL AND credential_id IS NOT NULL)));
CREATE TABLE "environments" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete restrict, "name" text not null, "slug" text not null, "environment_type" text default 'CUSTOM' not null, "description" text default '' not null, "created_at" bigint not null, "updated_at" bigint not null, "repository_env_file" text, "archived_at" bigint, "default_target_selection_json" text, constraint "environments_uq_0" unique ("project_id", "slug"));
CREATE TABLE execution_flow_runs (
      id text primary key not null,
      project_id text not null,
      graph_id text not null,
      version integer not null,
      flow_id text not null,
      flow_name text not null,
      created_by text not null references users(id) on delete restrict,
      idempotency_key text not null,
      request_hash text not null,
      configuration_hash text not null,
      inputs_json text not null,
      status text not null,
      created_at bigint not null,
      finished_at bigint,
      parent_run_id text references execution_flow_runs(id) on delete restrict,
      task_id text unique references tasks(id) on delete restrict, "trigger_type" text, "workspace_path" text, "execution_server_id" text, "execution_admitted_at" bigint, "operation_schedule_run_id" text references "operation_schedule_runs" ("id") on delete set null, "workspace_cleanup_after" bigint, "workspace_cleaned_at" bigint, "deleted_at" bigint,
      foreign key (project_id, graph_id) references execution_graphs(project_id, id) on delete restrict,
      foreign key (graph_id, version) references execution_graph_versions(graph_id, version) on delete restrict,
      unique (project_id, created_by, idempotency_key)
    );
CREATE TABLE execution_graph_source_observations (
      project_id text not null references projects(id),
      flow_id text not null,
      repository_id text not null references repositories(id),
      ref text not null,
      commit_sha text not null,
      sequence integer not null,
      event_id text references execution_graph_trigger_events(id),
      last_checked_at bigint not null,
      primary key (project_id, flow_id, repository_id, ref)
    );
CREATE TABLE "execution_graph_trigger_event_runs" ("event_id" text not null references "execution_graph_trigger_events" ("id") on delete cascade, "run_id" text not null unique references "execution_flow_runs" ("id") on delete restrict, constraint "execution_graph_trigger_event_run_pk" primary key ("event_id", "run_id"));
CREATE TABLE execution_graph_trigger_events (
      id text primary key not null,
      trigger_id text not null references execution_graph_triggers(id) on delete restrict,
      event_key text not null,
      request_hash text not null,
      input_value text,
      status text not null,
      run_id text references execution_flow_runs(id) on delete restrict,
      error text,
      created_at bigint not null,
      finished_at bigint, "graph_version" integer, "flow_id" text, "rule_revision" text, "resolved_inputs" text, duplicate_of text,
      unique (trigger_id, event_key)
    );
CREATE TABLE execution_graph_triggers (
      id text primary key not null,
      project_id text not null references execution_graphs(project_id) on delete restrict,
      flow_id text not null,
      version integer not null check (version > 0),
      name text not null,
      kind text not null check (kind in ('CRON', 'WEBHOOK', 'API', 'UPSTREAM')),
      config_json text not null,
      enabled integer not null check (enabled in (0, 1)),
      next_at bigint,
      created_by text not null references users(id) on delete restrict,
      created_at bigint not null,
      updated_at bigint not null
    , source_checked_at bigint, source_error text);
CREATE TABLE execution_graph_versions (
      id text primary key not null,
      graph_id text not null references execution_graphs(id) on delete restrict,
      version integer not null check (version >= 1),
      source_revision integer not null,
      definition_json text not null,
      created_at bigint not null,
      created_by text not null references users(id) on delete restrict, "retired_at" bigint, "operation_plan_version_id" text references "operation_plan_versions" ("id") on delete restrict, "credential_paths_json" text,
      unique (graph_id, version), unique (graph_id, source_revision)
    );
CREATE TABLE execution_graphs (
      id text primary key not null,
      project_id text not null unique references projects(id) on delete restrict,
      revision integer not null check (revision >= 1),
      draft_json text not null,
      published_version integer,
      created_at bigint not null,
      updated_at bigint not null,
      unique (project_id, id)
    );
CREATE TABLE execution_node_runs (
      id text primary key not null,
      run_id text not null references execution_flow_runs(id) on delete restrict,
      node_id text not null,
      name text not null,
      node_type text not null,
      position integer not null,
      status text not null,
      log text not null,
      started_at bigint,
      finished_at bigint,
      task_id text unique references tasks(id) on delete restrict,
      child_run_id text unique references execution_flow_runs(id) on delete restrict,
      output_json text,
      dispatch_json text, "evidence_json" text,
      unique (run_id, node_id), unique (run_id, position)
    );
CREATE TABLE "external_cycles" ("job_id" text not null references "external_jobs" ("id") on delete cascade, "due" bigint not null, "deadline" bigint not null, "state" text not null, "abnormal_at" bigint, "recovered_at" bigint, constraint "external_cycle_identity" primary key ("job_id", "due"));
CREATE TABLE "external_jobs" ("id" text primary key, "service_id" text not null references "services" ("id") on delete cascade, "name" text not null, "cron" text not null, "zone" text not null, "grace" integer not null, "digest" text, "enabled" integer not null, "next_due" bigint not null, "wake_at" bigint not null, "last_received" bigint, "last_success" bigint);
CREATE TABLE "external_receipts" ("id" text primary key, "job_id" text not null references "external_jobs" ("id") on delete cascade, "run_key" text, "planned" bigint, "due" bigint, "result" text not null, "summary" text not null, "received" bigint not null, constraint "external_run_identity" unique ("job_id", "run_key"));
CREATE TABLE "external_subscriptions" ("job_id" text not null references "external_jobs" ("id") on delete cascade, "user_id" text not null references "users" ("id") on delete cascade, constraint "external_subscriber" primary key ("job_id", "user_id"));
CREATE TABLE "git_source_repos" ("source_id" text not null references "git_sources" ("id") on delete cascade, "remote_id" text not null, "owner" text not null, "full_path" text not null, "name" text not null, "description" text not null, "web_url" text not null, "clone_url" text not null, "default_branch" text, "visibility" text not null, "archived" integer not null, constraint "git_source_repo_pk" primary key ("source_id", "remote_id"));
CREATE TABLE "git_sources" ("id" text primary key, "name" text not null, "provider" text not null, "instance" text not null, "account" text not null, "credential_id" text references "credentials" ("id") on delete restrict, "share_private" integer not null, "enabled" integer not null, "state" text not null, "last_success" bigint, "started_at" bigint, "sync_id" text, "cache_nonce" text);
CREATE TABLE "image_rebuild_previews" ("id" text primary key, "project_id" text not null references "projects" ("id") on delete cascade, "user_id" text not null references "users" ("id") on delete cascade, "plan_json" text not null, "expires_at" bigint not null, "task_id" text);
CREATE TABLE "incident_cases" ("id" text primary key, "anchor_id" text not null unique references "service_monitor_events" ("id") on delete cascade, "owner_id" text, "revision" integer not null, "reviewed_at" bigint, "latest_note" text not null, "latest_task" text);
CREATE TABLE "incident_history" ("id" text primary key, "case_id" text not null references "incident_cases" ("id") on delete cascade, "revision" integer not null, "action" text not null, "actor" text not null, "previous_owner" text, "next_owner" text, "note" text not null, "task_id" text, "at" bigint not null, constraint "incident_case_revision" unique ("case_id", "revision"));
CREATE TABLE "incident_snapshots" ("id" text primary key, "server_id" text not null references "servers" ("id") on delete cascade, "server_name" text not null, "started_at" bigint not null, "finished_at" bigint, "status" text not null, "data_json" text);
CREATE TABLE "interactive_command_inputs" ("id" text not null primary key, "task_target_id" text not null references "task_targets" ("id") on delete cascade, "sequence" bigint not null, "created_at" bigint not null, "encrypted_input" text not null, constraint "interactive_command_inputs_target_sequence" unique ("task_target_id", "sequence"));
CREATE TABLE "kysely_migration" ("name" varchar(255) not null primary key, "timestamp" varchar(255) not null);
INSERT INTO "kysely_migration" VALUES('001_initial','2000-01-01T00:00:00.000Z');
INSERT INTO "kysely_migration" VALUES('002_administrator_password','2000-01-01T00:00:00.001Z');
INSERT INTO "kysely_migration" VALUES('003_pipeline_webhooks','2000-01-01T00:00:00.002Z');
INSERT INTO "kysely_migration" VALUES('004_artifact_archives','2000-01-01T00:00:00.003Z');
INSERT INTO "kysely_migration" VALUES('005_batch_operations','2000-01-01T00:00:00.004Z');
INSERT INTO "kysely_migration" VALUES('006_artifact_deployment','2000-01-01T00:00:00.005Z');
INSERT INTO "kysely_migration" VALUES('007_release_protection','2000-01-01T00:00:00.006Z');
INSERT INTO "kysely_migration" VALUES('008_artifact_retention','2000-01-01T00:00:00.007Z');
INSERT INTO "kysely_migration" VALUES('009_pushed_image_archives','2000-01-01T00:00:00.008Z');
INSERT INTO "kysely_migration" VALUES('010_operation_schedules','2000-01-01T00:00:00.009Z');
INSERT INTO "kysely_migration" VALUES('011_notifications','2000-01-01T00:00:00.010Z');
INSERT INTO "kysely_migration" VALUES('012_direct_deployment_selection','2000-01-01T00:00:00.011Z');
INSERT INTO "kysely_migration" VALUES('013_repository_branch_cache','2000-01-01T00:00:00.012Z');
INSERT INTO "kysely_migration" VALUES('014_pipeline_triggers','2000-01-01T00:00:00.013Z');
INSERT INTO "kysely_migration" VALUES('015_automatic_execution_mode','2000-01-01T00:00:00.014Z');
INSERT INTO "kysely_migration" VALUES('016_ai_failure_handling','2000-01-01T00:00:00.015Z');
INSERT INTO "kysely_migration" VALUES('017_linux_monitoring','2000-01-01T00:00:00.016Z');
INSERT INTO "kysely_migration" VALUES('018_project_execution_graphs','2000-01-01T00:00:00.017Z');
INSERT INTO "kysely_migration" VALUES('019_execution_graph_triggers','2000-01-01T00:00:00.018Z');
INSERT INTO "kysely_migration" VALUES('020_project_variables','2000-01-01T00:00:00.019Z');
INSERT INTO "kysely_migration" VALUES('021_graph_artifact_provenance','2000-01-01T00:00:00.020Z');
INSERT INTO "kysely_migration" VALUES('022_service_source_reviews','2000-01-01T00:00:00.021Z');
INSERT INTO "kysely_migration" VALUES('023_project_resource_lifecycle','2000-01-01T00:00:00.022Z');
INSERT INTO "kysely_migration" VALUES('024_environment_execution_settings','2000-01-01T00:00:00.023Z');
INSERT INTO "kysely_migration" VALUES('025_artifact_source_manifest','2000-01-01T00:00:00.024Z');
INSERT INTO "kysely_migration" VALUES('026_repository_source_reviews','2000-01-01T00:00:00.025Z');
INSERT INTO "kysely_migration" VALUES('027_service_compose_templates','2000-01-01T00:00:00.026Z');
INSERT INTO "kysely_migration" VALUES('028_service_addresses','2000-01-01T00:00:00.027Z');
INSERT INTO "kysely_migration" VALUES('029_project_environment_sets','2000-01-01T00:00:00.028Z');
INSERT INTO "kysely_migration" VALUES('030_graph_node_evidence','2000-01-01T00:00:00.029Z');
INSERT INTO "kysely_migration" VALUES('031_artifact_physical_instances','2000-01-01T00:00:00.030Z');
INSERT INTO "kysely_migration" VALUES('032_artifact_cleanup_jobs','2000-01-01T00:00:00.031Z');
INSERT INTO "kysely_migration" VALUES('033_deployment_release_scope','2000-01-01T00:00:00.032Z');
INSERT INTO "kysely_migration" VALUES('034_initial_password_reminder','2000-01-01T00:00:00.033Z');
INSERT INTO "kysely_migration" VALUES('035_remove_project_dependencies','2000-01-01T00:00:00.034Z');
INSERT INTO "kysely_migration" VALUES('036_graph_trigger_event_snapshots','2000-01-01T00:00:00.035Z');
INSERT INTO "kysely_migration" VALUES('037_execution_graph_source_triggers','2000-01-01T00:00:00.036Z');
INSERT INTO "kysely_migration" VALUES('038_server_automatic_execution','2000-01-01T00:00:00.037Z');
INSERT INTO "kysely_migration" VALUES('039_deployment_health_observation','2000-01-01T00:00:00.038Z');
INSERT INTO "kysely_migration" VALUES('040_release_attempt_scopes','2000-01-01T00:00:00.039Z');
INSERT INTO "kysely_migration" VALUES('041_execution_flow_workspace','2000-01-01T00:00:00.040Z');
INSERT INTO "kysely_migration" VALUES('042_remove_project_views','2000-01-01T00:00:00.041Z');
INSERT INTO "kysely_migration" VALUES('043_execution_server_queue','2000-01-01T00:00:00.042Z');
INSERT INTO "kysely_migration" VALUES('044_shared_server_queue','2000-01-01T00:00:00.043Z');
INSERT INTO "kysely_migration" VALUES('045_interactive_command_inputs','2000-01-01T00:00:00.044Z');
INSERT INTO "kysely_migration" VALUES('047_service_address_bindings','2000-01-01T00:00:00.045Z');
INSERT INTO "kysely_migration" VALUES('048_retire_command_templates','2000-01-01T00:00:00.046Z');
INSERT INTO "kysely_migration" VALUES('049_operation_graph_projections','2000-01-01T00:00:00.047Z');
INSERT INTO "kysely_migration" VALUES('050_upstream_trigger_event_runs','2000-01-01T00:00:00.048Z');
INSERT INTO "kysely_migration" VALUES('051_project_artifact_definitions','2000-01-01T00:00:00.049Z');
INSERT INTO "kysely_migration" VALUES('052_artifact_definition_paths','2000-01-01T00:00:00.050Z');
INSERT INTO "kysely_migration" VALUES('053_artifact_definition_slugs','2000-01-01T00:00:00.051Z');
INSERT INTO "kysely_migration" VALUES('054_execution_workspace_cleanup','2000-01-01T00:00:00.052Z');
INSERT INTO "kysely_migration" VALUES('055_task_run_record_deletion','2000-01-01T00:00:00.053Z');
INSERT INTO "kysely_migration" VALUES('056_single_enabled_ai_provider','2000-01-01T00:00:00.054Z');
INSERT INTO "kysely_migration" VALUES('057_ai_conversation_settings','2000-01-01T00:00:00.055Z');
INSERT INTO "kysely_migration" VALUES('058_ai_proposal_conversation','2000-01-01T00:00:00.056Z');
INSERT INTO "kysely_migration" VALUES('059_server_image_inventory','2000-01-01T00:00:00.057Z');
INSERT INTO "kysely_migration" VALUES('060_service_runtime_identity','2000-01-01T00:00:00.058Z');
INSERT INTO "kysely_migration" VALUES('061_service_log_collection','2000-01-01T00:00:00.059Z');
INSERT INTO "kysely_migration" VALUES('062_registry_browse_cache','2000-01-01T00:00:00.060Z');
INSERT INTO "kysely_migration" VALUES('063_audit_history_order','2000-01-01T00:00:00.061Z');
INSERT INTO "kysely_migration" VALUES('064_service_monitors','2000-01-01T00:00:00.062Z');
INSERT INTO "kysely_migration" VALUES('065_service_runtime_discovery','2000-01-01T00:00:00.063Z');
INSERT INTO "kysely_migration" VALUES('066_runtime_operations','2000-01-01T00:00:00.064Z');
INSERT INTO "kysely_migration" VALUES('067_release_batches','2000-01-01T00:00:00.065Z');
INSERT INTO "kysely_migration" VALUES('068_alarm_handling','2000-01-01T00:00:00.066Z');
INSERT INTO "kysely_migration" VALUES('069_monitor_maintenance','2000-01-01T00:00:00.067Z');
INSERT INTO "kysely_migration" VALUES('070_saved_targets','2000-01-01T00:00:00.068Z');
INSERT INTO "kysely_migration" VALUES('071_configuration_inspections','2000-01-01T00:00:00.069Z');
INSERT INTO "kysely_migration" VALUES('072_delivery_flow_catalog','2000-01-01T00:00:00.070Z');
INSERT INTO "kysely_migration" VALUES('073_portal_favorites','2000-01-01T00:00:00.071Z');
INSERT INTO "kysely_migration" VALUES('074_address_probes','2000-01-01T00:00:00.072Z');
INSERT INTO "kysely_migration" VALUES('075_service_version_checks','2000-01-01T00:00:00.073Z');
INSERT INTO "kysely_migration" VALUES('076_config_file_distribution','2000-01-01T00:00:00.074Z');
INSERT INTO "kysely_migration" VALUES('077_mount_capacity','2000-01-01T00:00:00.075Z');
INSERT INTO "kysely_migration" VALUES('078_service_postgres_protection','2000-01-01T00:00:00.076Z');
INSERT INTO "kysely_migration" VALUES('079_address_diagnostics','2000-01-01T00:00:00.077Z');
INSERT INTO "kysely_migration" VALUES('080_credential_usage_checks','2000-01-01T00:00:00.078Z');
INSERT INTO "kysely_migration" VALUES('081_incident_snapshots','2000-01-01T00:00:00.079Z');
INSERT INTO "kysely_migration" VALUES('082_docker_mount_reports','2000-01-01T00:00:00.080Z');
INSERT INTO "kysely_migration" VALUES('083_runtime_change_links','2000-01-01T00:00:00.081Z');
INSERT INTO "kysely_migration" VALUES('084_incident_collaboration','2000-01-01T00:00:00.082Z');
INSERT INTO "kysely_migration" VALUES('085_external_jobs','2000-01-01T00:00:00.083Z');
INSERT INTO "kysely_migration" VALUES('086_server_docker_socket','2000-01-01T00:00:00.084Z');
INSERT INTO "kysely_migration" VALUES('087_container_recreations','2000-01-01T00:00:00.085Z');
INSERT INTO "kysely_migration" VALUES('088_built_image_identity','2000-01-01T00:00:00.086Z');
INSERT INTO "kysely_migration" VALUES('089_image_rebuild_provenance','2000-01-01T00:00:00.087Z');
INSERT INTO "kysely_migration" VALUES('090_docker_app_transfers','2000-01-01T00:00:00.088Z');
INSERT INTO "kysely_migration" VALUES('091_docker_fleet','2000-01-01T00:00:00.089Z');
INSERT INTO "kysely_migration" VALUES('092_runtime_engine_identity','2000-01-01T00:00:00.090Z');
INSERT INTO "kysely_migration" VALUES('093_git_sources','2000-01-01T00:00:00.091Z');
CREATE TABLE "kysely_migration_lock" ("id" varchar(255) not null primary key, "is_locked" integer default 0 not null);
INSERT INTO "kysely_migration_lock" VALUES('migration_lock',0);
CREATE TABLE "maintenance_window_servers" ("window_id" text not null references "maintenance_windows" ("id") on delete cascade, "server_id" text not null, "server_name" text not null, constraint "maintenance_window_server" primary key ("window_id", "server_id"));
CREATE TABLE "maintenance_windows" ("id" text primary key, "scope_type" text not null, "scope_id" text not null, "scope_name" text not null, "reason" text not null, "starts_at" bigint not null, "ends_at" bigint not null, "ended_at" bigint, "created_at" bigint not null, constraint "maintenance_time_range" check (ends_at > starts_at));
CREATE TABLE "monitor_hosts" ("server_id" text not null primary key references "servers" ("id") on delete cascade, "enabled" integer not null, "interface_name" text, "next_at" bigint not null, "lease" text, "lease_until" bigint not null, "failures" integer not null, "attempt_at" bigint, "sampled_at" bigint, "raw_json" text, "metrics_json" text, "error" text);
CREATE TABLE "monitor_samples" ("id" text not null primary key, "server_id" text not null references "servers" ("id") on delete cascade, "at" bigint not null, "raw_json" text, "metrics_json" text);
CREATE TABLE "monitor_settings" ("id" integer not null primary key, "enabled" integer not null, "interval_seconds" integer not null, "retention_days" integer not null, "concurrency" integer not null);
INSERT INTO "monitor_settings" VALUES(1,0,60,7,3);
CREATE TABLE "mount_capacity_events" ("id" text primary key, "server_id" text not null references "servers" ("id") on delete cascade, "mount" text not null, "kind" text not null, "used_percent" integer not null, "available_bytes" bigint not null, "created_at" bigint not null);
CREATE TABLE "mount_capacity_hosts" ("server_id" text primary key references "servers" ("id") on delete cascade, "used_percent" integer default 90 not null, "consecutive_samples" integer default 3 not null, "state_json" text default '[]' not null);
CREATE TABLE "mount_capacity_notices" ("id" text primary key, "event_id" text not null references "mount_capacity_events" ("id") on delete cascade, "user_id" text not null references "users" ("id") on delete cascade, "read_at" bigint, constraint "mount_capacity_event_receipt" unique ("event_id", "user_id"));
CREATE TABLE "notification_events" ("id" text not null primary key, "task_id" text not null references "tasks" ("id") on delete restrict, "project_id" text not null references "projects" ("id") on delete restrict, "service_id" text references "services" ("id") on delete restrict, "environment_id" text references "environments" ("id") on delete restrict, "stage" text not null, "level" text not null, "status" text not null, "summary_json" text not null, "created_at" bigint not null, constraint "notification_events_uq_0" unique ("task_id", "stage"));
CREATE TABLE "notification_mail" ("id" text not null primary key, "notification_id" text not null references "user_notifications" ("id") on delete cascade, "status" text not null, "attempts" integer default 0 not null, "available_at" bigint not null, "lease_id" text, "lease_expires_at" bigint, "sent_at" bigint, "error" text, constraint "notification_mail_uq_0" unique ("notification_id"));
CREATE TABLE "notification_preferences" ("user_id" text not null primary key references "users" ("id") on delete cascade, "email" text, "email_enabled" integer default 0 not null, "minimum_level" text default 'FAILURE' not null, "verified_at" bigint, "verification_hash" text, "verification_expires_at" bigint, "verification_requested_at" bigint, "verification_attempts" integer default 0 not null);
CREATE TABLE "notification_subscriptions" ("user_id" text not null references "users" ("id") on delete cascade, "project_id" text not null references "projects" ("id") on delete cascade, "stage" text not null, constraint "notification_subscriptions_pk" primary key ("user_id", "project_id", "stage"));
CREATE TABLE "operation_plan_versions" ("id" text not null primary key, "plan_id" text not null references "operation_plans" ("id") on delete restrict, "version" integer not null, "schema_version" integer default 1 not null, "definition_json" text not null, "created_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, constraint "operation_plan_versions_uq_0" unique ("plan_id", "version"), constraint "operation_plan_versions_ck_0" check (version >= 1));
CREATE TABLE "operation_plans" ("id" text not null primary key, "name" text not null, "description" text default '' not null, "category" text default 'CUSTOM' not null, "enabled" integer default 1 not null, "current_version" integer default 1 not null, "created_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, "updated_at" bigint not null, constraint "operation_plans_ck_0" check (enabled IN (0, 1)), constraint "operation_plans_ck_1" check (current_version >= 1));
CREATE TABLE "operation_schedule_runs" ("id" text not null primary key, "schedule_id" text not null references "operation_schedules" ("id") on delete restrict, "scheduled_at" bigint not null, "triggered_at" bigint not null, "status" text not null, "reason" text, "task_id" text references "tasks" ("id") on delete restrict, "confirmation_expires_at" bigint, "missed_until" bigint, "snapshot_json" text not null, constraint "operation_schedule_runs_uq_0" unique ("schedule_id", "scheduled_at"));
CREATE TABLE "operation_schedules" ("id" text not null primary key, "name" text not null, "owner_id" text not null references "users" ("id") on delete restrict, "kind" text not null, "source_id" text not null, "source_version" integer not null, "config_json" text not null, "approved_targets_json" text not null, "status" text not null, "status_reason" text, "next_run_at" bigint, "revision" integer default 1 not null, "created_at" bigint not null, "updated_at" bigint not null);
CREATE TABLE "operations_notices" ("id" text primary key, "user_id" text not null references "users" ("id") on delete cascade, "event_key" text not null, "project_id" text, "title" text not null, "message" text not null, "href" text not null, "level" text not null, "created_at" bigint not null, "read_at" bigint, constraint "operations_notice_recipient" unique ("event_key", "user_id"));
CREATE TABLE "pipeline_runs" ("id" text not null primary key, "task_id" text not null references "tasks" ("id") on delete restrict, "pipeline_id" text not null references "pipelines" ("id") on delete restrict, "pipeline_version_id" text not null references "pipeline_versions" ("id") on delete restrict, "project_id" text not null references "projects" ("id") on delete restrict, "service_id" text not null references "services" ("id") on delete restrict, "environment_id" text not null references "environments" ("id") on delete restrict, "git_ref" text not null, "commit_sha" text not null, "build_location_snapshot" text not null, "artifact_type_snapshot" text not null, "trigger_type" text default 'MANUAL' not null, "created_at" bigint not null, "target_selection_json" text, "target_id" text references "deployment_targets" ("id") on delete restrict, constraint "pipeline_runs_uq_0" unique ("task_id"));
CREATE TABLE "pipeline_trigger_history" ("id" text not null primary key, "pipeline_id" text not null references "pipelines" ("id") on delete restrict, "kind" text not null, "status" text not null, "version" integer, "environment_id" text, "branch" text, "commit_sha" text, "mode" text, "task_id" text, "reason" text, "scheduled_at" bigint, "trigger_id" text, "created_at" bigint not null, constraint "pipeline_trigger_history_uq_0" unique ("trigger_id", "scheduled_at"));
CREATE TABLE "pipeline_triggers" ("id" text not null primary key, "pipeline_id" text not null references "pipelines" ("id") on delete restrict, "kind" text not null, "version" integer not null, "environment_id" text not null, "branch" text not null, "repository_id" text not null, "owner_id" text not null, "configuration_hash" text not null, "repository_hash" text not null, "timing_json" text not null, "target_json" text, "mode" text not null, "build_current" integer not null, "baseline_sha" text, "status" text not null, "reason" text, "next_at" bigint, "anchor_at" bigint not null, "lease_id" text, "lease_until" bigint, "failures" integer not null);
CREATE TABLE "pipeline_versions" ("id" text not null primary key, "pipeline_id" text not null references "pipelines" ("id") on delete restrict, "version" integer not null, "schema_version" integer default 1 not null, "definition_json" text not null, "created_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, constraint "pipeline_versions_uq_0" unique ("pipeline_id", "version"), constraint "pipeline_versions_ck_0" check (version >= 1));
CREATE TABLE "pipeline_webhooks" ("pipeline_id" text primary key references "pipelines" ("id") on delete cascade, "pipeline_version" integer not null, "configuration_hash" text not null, "environment_id" text not null references "environments" ("id"), "secret_credential_id" text not null references "credentials" ("id"), "created_by" text not null references "users" ("id"), "branch" text not null, "repository_key" text not null, "enabled" integer default 1 not null check (enabled in (0, 1)), "created_at" bigint not null, "updated_at" bigint not null, "target_selection_json" text, "target_id" text references "deployment_targets" ("id") on delete restrict, "follow_mode" integer default 0 not null, "confirmed_mode" text default 'BUILD_ONLY' not null);
CREATE TABLE "pipelines" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete restrict, "service_id" text not null references "services" ("id") on delete restrict, "name" text not null, "enabled" integer default 1 not null, "current_version" integer default 1 not null, "created_at" bigint not null, "updated_at" bigint not null, constraint "pipelines_ck_0" check (enabled IN (0, 1)), constraint "pipelines_ck_1" check (current_version >= 1));
CREATE TABLE "project_addresses" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete restrict, "service_id" text references "services" ("id") on delete restrict, "environment_id" text references "environments" ("id") on delete restrict, "name" text not null, "url" text not null, "address_type" text default 'WEB' not null, "visibility" text default 'INTERNAL' not null, "description" text default '' not null);
CREATE TABLE "project_artifact_definition_services" ("artifact_definition_id" text not null references "project_artifact_definitions" ("id") on delete cascade, "service_id" text not null references "services" ("id") on delete restrict, constraint "project_artifact_definition_service_pk" primary key ("artifact_definition_id", "service_id"));
CREATE TABLE "project_artifact_definitions" ("id" text primary key, "project_id" text not null references "projects" ("id") on delete cascade, "slug" text not null, "kind" text not null, "description" text not null, "created_at" bigint not null, "updated_at" bigint not null, "relative_path" text, "name" text default '' not null, constraint "project_artifact_definition_name" unique ("project_id", "slug"), constraint "project_artifact_definition_kind" check (kind in ('FILE', 'DIRECTORY', 'DOCKER_IMAGE')));
CREATE TABLE "project_environment_set_variables" ("id" text not null primary key, "environment_set_id" text not null references "project_environment_sets" ("id") on delete cascade, "key" text not null, "value_text" text, "credential_id" text references "credentials" ("id") on delete restrict, "is_secret" integer default 0 not null, "description" text default '' not null, "created_at" bigint not null, "updated_at" bigint not null, constraint "project_environment_set_variables_uq_0" unique ("environment_set_id", "key"), constraint "project_environment_set_variables_ck_0" check (length(key) between 1 and 128), constraint "project_environment_set_variables_ck_1" check ((is_secret = 0 and value_text is not null and credential_id is null) or (is_secret = 1 and value_text is null and credential_id is not null)));
CREATE TABLE "project_environment_sets" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete cascade, "name" text not null, "description" text default '' not null, "revision" integer default 1 not null, "archived_at" bigint, "created_at" bigint not null, "updated_at" bigint not null, constraint "project_environment_sets_ck_0" check (revision >= 1), constraint "project_environment_sets_ck_1" check (length(name) between 1 and 100));
CREATE TABLE "project_variables" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete cascade, "key" text not null, "value_text" text, "credential_id" text references "credentials" ("id") on delete restrict, "is_secret" integer default 0 not null, "description" text default '' not null, "created_at" bigint default 0 not null, "updated_at" bigint default 0 not null, constraint "project_variables_uq_0" unique ("project_id", "key"), constraint "project_variables_ck_0" check ((is_secret = 0 AND value_text IS NOT NULL AND credential_id IS NULL) OR (is_secret = 1 AND value_text IS NULL AND credential_id IS NOT NULL)));
CREATE TABLE "projects" ("id" text not null primary key, "name" text not null, "slug" text not null, "description" text default '' not null, "icon" text default '' not null, "tags_json" text default '[]' not null, "status" text default 'ACTIVE' not null, "created_by" text not null references "users" ("id") on delete restrict, "deleted_at" bigint, "created_at" bigint not null, "updated_at" bigint not null, constraint "projects_uq_0" unique ("slug"));
CREATE TABLE "registries" ("id" text not null primary key, "name" text not null, "registry_url" text not null, "credential_id" text references "credentials" ("id") on delete restrict, "created_at" bigint not null, "cache_revision" integer default 0 not null);
CREATE TABLE "registry_repositories" ("registry_id" text not null references "registries" ("id") on delete cascade, "repository" text not null, constraint "registry_repository_key" primary key ("registry_id", "repository"));
CREATE TABLE "registry_tags" ("registry_id" text not null, "repository" text not null, "tag" text not null, "page_after" text, constraint "registry_tag_key" primary key ("registry_id", "repository", "tag"), constraint "registry_tag_repository" foreign key ("registry_id", "repository") references "registry_repositories" ("registry_id", "repository") on delete cascade);
CREATE TABLE "release_batch_members" ("run_id" text primary key references "execution_flow_runs" ("id") on delete cascade, "batch_id" text not null references "release_batches" ("id") on delete cascade, "server_id" text not null, "attempt" integer not null, "previous_id" text, constraint "release_batch_member_attempt" unique ("batch_id", "server_id", "attempt"));
CREATE TABLE "release_batches" ("id" text primary key, "project_id" text not null references "projects" ("id") on delete cascade, "inputs_json" text not null, "created_at" bigint not null);
CREATE TABLE "repositories" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete restrict, "name" text not null, "provider" text default 'CUSTOM' not null, "clone_url" text not null, "credential_id" text references "credentials" ("id") on delete restrict, "default_branch" text default 'main' not null, "description" text default '' not null, "created_at" bigint not null, "updated_at" bigint not null, "branch_cache_json" text, "branch_checked_at" bigint, "branch_error" text, "branch_request_id" text, "archived_at" bigint, "git_source_id" text, "git_instance" text, "git_remote_id" text);
CREATE TABLE "repository_source_reviews" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete cascade, "service_id" text not null references "services" ("id") on delete cascade, "environment_id" text not null references "environments" ("id") on delete cascade, "repository_id" text not null references "repositories" ("id") on delete restrict, "commit_sha" text not null, "decision" text not null, "reason" text, "reviewed_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, "updated_at" bigint not null, constraint "repository_source_reviews_uq_0" unique ("project_id", "service_id", "environment_id", "repository_id", "commit_sha"), constraint "repository_source_reviews_ck_0" check (decision in ('APPROVED', 'REVOKED')), constraint "repository_source_reviews_ck_1" check (length(commit_sha) in (40, 64)));
CREATE TABLE "runtime_change_links" ("operation_id" text not null references "runtime_operations" ("id") on delete cascade, "location_id" text not null, "service_id" text, "project_id" text, constraint "runtime_change_identity" primary key ("operation_id", "location_id"));
CREATE TABLE "runtime_operations" ("id" text primary key, "server_id" text not null references "servers" ("id") on delete cascade, "actor_id" text not null, "type" text not null, "instance_id" text not null, "name" text not null, "action" text not null, "status" text not null, "observed" text, "observed_at" bigint, "created_at" bigint not null, "engine_id" text);
CREATE TABLE "saved_targets" ("id" text primary key, "name" text not null, "tags_json" text not null, "include_json" text not null, "exclude_json" text not null, "revision" integer not null, "created_by" text not null references "users" ("id"), "confirmed_json" text, "confirmed_at" bigint);
CREATE TABLE "server_group_members" ("group_id" text not null references "server_groups" ("id") on delete cascade, "server_id" text not null references "servers" ("id") on delete cascade, "created_at" bigint not null, "sort_order" integer default 0 not null, constraint "server_group_members_pk" primary key ("group_id", "server_id"));
CREATE TABLE "server_groups" ("id" text not null primary key, "name" text not null, "description" text default '' not null, "created_at" bigint not null);
CREATE TABLE "server_image_inventories" ("server_id" text primary key references "servers" ("id") on delete cascade, "endpoint" text not null, "observed_at" bigint not null, "images_json" text not null);
CREATE TABLE "servers" ("id" text not null primary key, "name" text not null, "host" text not null, "port" integer default 22 not null, "username" text not null, "credential_id" text references "credentials" ("id") on delete restrict, "os_type" text, "host_key_fingerprint" text, "status" text default 'UNKNOWN' not null, "last_checked_at" bigint, "tags_json" text default '[]' not null, "is_active" integer default 1 not null, "created_at" bigint not null, "updated_at" bigint not null, "description" text default '' not null, "automatic_execution_credential_nonce" text, "docker_socket_path" text default '/var/run/docker.sock' not null, constraint "servers_ck_0" check (port >= 1 AND port <= 65535), constraint "servers_ck_1" check (is_active IN (0, 1)));
CREATE TABLE "service_addresses" ("id" text not null primary key, "service_id" text not null references "services" ("id") on delete cascade, "name" text not null, "url" text not null, "position" integer not null, "binding_server_id" text references "servers" ("id") on delete set null, "binding_json" text, constraint "service_addresses_uq_0" unique ("service_id", "position"), constraint "service_addresses_ck_0" check (position >= 0));
CREATE TABLE "service_compose_templates" ("id" text not null primary key, "service_id" text not null references "services" ("id") on delete cascade, "environment_id" text not null references "environments" ("id") on delete cascade, "version" integer not null, "content" text, "checksum" text, "created_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, constraint "service_compose_templates_uq_0" unique ("service_id", "environment_id", "version"), constraint "service_compose_templates_ck_0" check (version > 0), constraint "service_compose_templates_ck_1" check ((content is null and checksum is null) or (content is not null and length(checksum) = 64 and checksum is not null)));
CREATE TABLE "service_environment_configs" ("id" text not null primary key, "service_id" text not null references "services" ("id") on delete restrict, "environment_id" text not null references "environments" ("id") on delete restrict, "target_id" text references "deployment_targets" ("id") on delete restrict, "build_location" text, "artifact_type" text default 'FILE' not null, "deploy_method" text default 'FILE' not null, "working_directory" text default '' not null, "build_command" text default '' not null, "build_output_path" text default '' not null, "dockerfile_path" text default '' not null, "docker_context" text default '' not null, "deploy_path" text default '' not null, "compose_file_path" text default '' not null, "compose_project_name" text default '' not null, "start_command" text default '' not null, "stop_command" text default '' not null, "restart_command" text default '' not null, "health_check_json" text default '{}' not null, "config_json" text default '{}' not null, "created_at" bigint not null, "updated_at" bigint not null, "release_policy_json" text default '{}' not null, "target_selection_json" text, "execution_mode" text, constraint "service_environment_configs_uq_0" unique ("service_id", "environment_id"), constraint "service_environment_configs_ck_0" check (build_location IS NULL OR build_location IN ('TARGET', 'MANAGER')), constraint "service_environment_configs_ck_1" check (artifact_type IN ('FILE', 'DOCKER_IMAGE')), constraint "service_environment_configs_ck_2" check (deploy_method IN ('FILE', 'DOCKER_COMPOSE')));
CREATE TABLE "service_environment_variables" ("id" text not null primary key, "key" text not null, "value_text" text, "credential_id" text references "credentials" ("id") on delete restrict, "is_secret" integer default 0 not null, "service_id" text not null references "services" ("id") on delete restrict, "environment_id" text not null references "environments" ("id") on delete restrict, "description" text default '' not null, "created_at" bigint default 1000000000000 not null, "updated_at" bigint default 1000000000000 not null, constraint "service_environment_variables_next_uq_0" unique ("service_id", "environment_id", "key"), constraint "service_environment_variables_next_ck_0" check ((is_secret = 0 AND value_text IS NOT NULL AND credential_id IS NULL) OR (is_secret = 1 AND value_text IS NULL AND credential_id IS NOT NULL)));
CREATE TABLE "service_log_entries" (
      id text primary key, source_id text not null references "service_log_sources"(id) on delete cascade,
      instance_id text not null, instance_name text not null, at bigint not null, stream text not null, message text not null
    );
CREATE TABLE "service_log_sources" (
      id text primary key, monitor_id text not null references service_monitors(id) on delete cascade,
      project_id text references projects(id) on delete cascade, service_id text references services(id) on delete cascade,
      server_id text not null references servers(id) on delete cascade, type text not null, selector_json text not null,
      enabled integer not null, monitor_enabled integer not null, alerts_enabled integer not null, removed_at bigint,
      read_from bigint not null, next_at bigint not null, lease text, lease_until bigint not null,
      attempted_at bigint, succeeded_at bigint, error text,
      unique(monitor_id,server_id,type,selector_json)
    );
CREATE TABLE "service_log_streams" (
      source_id text not null references "service_log_sources"(id) on delete cascade, instance_id text not null,
      cursor text not null, updated_at bigint not null, primary key(source_id,instance_id)
    );
CREATE TABLE "service_monitor_deferred" ("location_id" text primary key references "service_log_sources" ("id") on delete cascade, "event_id" text not null references "service_monitor_events" ("id") on delete cascade);
CREATE TABLE "service_monitor_events" ("id" text primary key, "location_id" text not null references "service_log_sources" ("id") on delete cascade, "kind" text not null, "status" text not null, "level" text not null, "message" text not null, "created_at" bigint not null, "instances_json" text default '[]' not null, "host_event_id" text, "host_recovered_at" bigint);
CREATE TABLE "service_monitor_host_outages" ("server_id" text primary key references "servers" ("id") on delete cascade, "event_id" text not null references "service_monitor_events" ("id") on delete cascade);
CREATE TABLE "service_monitor_notices" ("id" text primary key, "event_id" text not null references "service_monitor_events" ("id") on delete cascade, "user_id" text not null references "users" ("id") on delete cascade, "read_at" bigint, "delivered_at" bigint, constraint "monitor_event_recipient" unique ("event_id", "user_id"));
CREATE TABLE "service_monitor_observations" ("location_id" text primary key references "service_log_sources" ("id") on delete cascade, "status" text not null, "checked_at" bigint, "message" text not null, "instances_json" text not null, "config_key" text not null, "next_at" bigint not null, "lease" text, "lease_until" bigint not null);
CREATE TABLE "service_monitor_responses" ("id" text primary key, "event_id" text not null references "service_monitor_events" ("id") on delete cascade, "plan_id" text not null references "operation_plans" ("id"), "task_id" text references "tasks" ("id") on delete cascade, "run_id" text references "execution_flow_runs" ("id") on delete cascade, "created_at" bigint not null);
CREATE TABLE service_monitors (
      id text primary key, name text not null, revision integer not null,
      project_id text references projects(id) on delete cascade,
      service_id text unique references services(id) on delete cascade, runtime_name text,
      check ((project_id is null and service_id is null) or (project_id is not null and service_id is not null))
    );
CREATE TABLE "service_portal_favorites" ("user_id" text not null references "users" ("id") on delete cascade, "service_id" text not null references "services" ("id") on delete cascade, constraint "service_portal_favorites_pk" primary key ("user_id", "service_id"));
CREATE TABLE "service_protection_configs" ("service_id" text primary key references "services" ("id"), "project_id" text not null references "projects" ("id"), "owner_id" text not null references "users" ("id"), "revision" integer not null, "config_json" text not null, "next_at" bigint, "cleanup_at" bigint not null, "updated_at" bigint not null);
CREATE TABLE "service_protection_copies" ("id" text primary key, "service_id" text not null references "services" ("id"), "task_id" text not null unique references "tasks" ("id"), "created_at" bigint not null, "source_server_id" text not null, "source_database" text not null, "storage_server_id" text not null, "physical_json" text not null, "vault_json" text not null, "pinned" integer not null, "status" text not null, "last_verified_at" bigint, "delete_task_id" text);
CREATE TABLE "service_protection_jobs" ("task_id" text primary key references "tasks" ("id"), "service_id" text not null references "services" ("id"), "kind" text not null, "copy_id" text, "snapshot_json" text not null, "created_at" bigint not null, "error_code" text, "verified_database" text, "validation_server_id" text, "verified_at" bigint);
CREATE TABLE "service_repositories" ("service_id" text not null references "services" ("id") on delete cascade, "repository_id" text not null references "repositories" ("id") on delete cascade, "repo_path" text default '.' not null, "role" text default 'SOURCE' not null, "is_primary" integer default 0 not null, constraint "service_repositories_pk" primary key ("service_id", "repository_id"), constraint "service_repositories_ck_0" check (is_primary IN (0, 1)));
CREATE TABLE "service_runtime_discovery" ("service_id" text not null references "services" ("id") on delete cascade, "server_id" text not null references "servers" ("id") on delete cascade, "revision" integer not null, "attempts" integer not null, "next_at" bigint, "suppressed" integer not null, "last_error" text, constraint "service_discovery_target" primary key ("service_id", "server_id"));
CREATE TABLE "service_source_reviews" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete cascade, "service_id" text not null references "services" ("id") on delete cascade, "environment_id" text not null references "environments" ("id") on delete cascade, "commit_sha" text not null, "decision" text not null, "reason" text, "reviewed_by" text not null references "users" ("id") on delete restrict, "created_at" bigint not null, "updated_at" bigint not null, constraint "service_source_reviews_uq_0" unique ("project_id", "service_id", "environment_id", "commit_sha"), constraint "service_source_reviews_ck_0" check (decision in ('APPROVED', 'REVOKED')), constraint "service_source_reviews_ck_1" check (length(commit_sha) in (40, 64)));
CREATE TABLE "service_version_observations" ("service_id" text not null references "services" ("id") on delete cascade, "environment_id" text not null references "environments" ("id") on delete cascade, "server_id" text not null, "scope_key" text not null, "actual" text not null, "checked_at" bigint not null, constraint "service_version_observation_key" primary key ("service_id", "environment_id", "server_id", "scope_key"));
CREATE TABLE "service_version_reports" ("id" text primary key, "service_id" text not null references "services" ("id") on delete cascade, "environment_id" text not null references "environments" ("id") on delete cascade, "created_at" bigint not null, "finished_at" bigint not null, "counts_json" text not null, "targets_json" text not null);
CREATE TABLE "services" ("id" text not null primary key, "project_id" text not null references "projects" ("id") on delete restrict, "name" text not null, "slug" text not null, "service_type" text default 'API' not null, "description" text default '' not null, "default_build_config_json" text default '{}' not null, "default_deploy_config_json" text default '{}' not null, "created_at" bigint not null, "updated_at" bigint not null, "archived_at" bigint, "revision" integer default 1 not null, "runtime_name" text, "log_settings_json" text default '{"enabled":false,"mode":"DOCKER","serverIds":[]}' not null, constraint "services_uq_0" unique ("project_id", "slug"));
CREATE TABLE "system_settings" ("key" text not null primary key, "value_json" text not null, "updated_at" bigint not null);
CREATE TABLE "task_steps" ("id" text not null primary key, "task_id" text not null references "tasks" ("id") on delete restrict, "task_target_id" text references "task_targets" ("id") on delete restrict, "execution_target_key" text not null, "step_key" text not null, "step_order" integer not null, "step_type" text not null, "status" text default 'PENDING' not null, "input_json" text default '{}' not null, "result_json" text, "exit_code" integer, "started_at" bigint, "finished_at" bigint, constraint "task_steps_uq_0" unique ("task_id", "execution_target_key", "step_key"));
CREATE TABLE "task_targets" ("id" text not null primary key, "task_id" text not null references "tasks" ("id") on delete restrict, "server_id" text references "servers" ("id") on delete restrict, "server_name_snapshot" text not null, "host_snapshot" text not null, "status" text default 'PENDING' not null, "exit_code" integer, "result_json" text, "started_at" bigint, "finished_at" bigint, "error_summary" text, "port_snapshot" integer default 22 not null, "username_snapshot" text default '' not null, "credential_id_snapshot" text references "credentials" ("id") on delete restrict, "fingerprint_snapshot" text, "release_scope_key" text, "execution_queued_at" bigint);
CREATE TABLE "tasks" ("id" text not null primary key, "task_type" text not null, "status" text default 'PENDING' not null, "origin" text default 'USER' not null, "priority" integer default 0 not null, "created_by" text not null references "users" ("id") on delete restrict, "project_id" text references "projects" ("id") on delete restrict, "service_id" text references "services" ("id") on delete restrict, "environment_id" text references "environments" ("id") on delete restrict, "target_id" text references "deployment_targets" ("id") on delete restrict, "operation_plan_version_id" text references "operation_plan_versions" ("id") on delete restrict, "payload_json" text not null, "result_json" text, "idempotency_key" text, "attempt_count" integer default 0 not null, "max_attempts" integer default 1 not null, "available_at" bigint default 0 not null, "lease_owner" text, "lease_expires_at" bigint, "heartbeat_at" bigint, "cancel_requested_at" bigint, "started_at" bigint, "finished_at" bigint, "log_file_key" text, "log_size_bytes" bigint default 0 not null, "error_summary" text, "created_at" bigint not null, "updated_at" bigint not null, "name" text default '' not null, "release_approved_by" text, "deleted_at" bigint, constraint "tasks_uq_0" unique ("idempotency_key"));
CREATE TABLE "user_notifications" ("id" text not null primary key, "event_id" text not null references "notification_events" ("id") on delete cascade, "user_id" text not null references "users" ("id") on delete cascade, "read_at" bigint, "created_at" bigint not null, constraint "user_notifications_uq_0" unique ("event_id", "user_id"));
CREATE TABLE "users" ("id" text not null primary key, "username" text not null, "password_hash" text not null, "role" text default 'VIEWER' not null, "status" text default 'ACTIVE' not null, "created_at" bigint not null, "updated_at" bigint not null, "must_change_password" integer default 0 not null check (must_change_password in (0, 1)), "password_change_recommended" integer default 0 not null check (password_change_recommended in (0, 1)), constraint "users_uq_0" unique ("username"), constraint "users_ck_0" check (role IN ('ADMIN', 'OPERATOR', 'VIEWER')), constraint "users_ck_1" check (status IN ('ACTIVE', 'DISABLED')));
CREATE INDEX "auth_sessions_expires_at_idx" on "auth_sessions" ("expires_at");
CREATE INDEX "servers_host_port_idx" on "servers" ("host", "port");
CREATE INDEX "repositories_project_id_idx" on "repositories" ("project_id");
CREATE INDEX "deployment_targets_name_idx" on "deployment_targets" ("name");
CREATE INDEX "pipelines_project_id_service_id_idx" on "pipelines" ("project_id", "service_id");
CREATE INDEX "tasks_status_available_at_priority_idx" on "tasks" ("status", "available_at", "priority");
CREATE INDEX "tasks_created_at_idx" on "tasks" ("created_at");
CREATE INDEX "tasks_lease_expires_at_idx" on "tasks" ("lease_expires_at");
CREATE INDEX "task_targets_task_id_status_idx" on "task_targets" ("task_id", "status");
CREATE INDEX "artifacts_service_id_created_at_idx" on "artifacts" ("service_id", "created_at");
CREATE INDEX "deployment_records_server_id_started_at_idx" on "deployment_records" ("server_id", "started_at");
CREATE INDEX "deployment_records_service_id_environment_id_started_at_idx" on "deployment_records" ("service_id", "environment_id", "started_at");
CREATE INDEX "ai_messages_conversation_id_created_at_idx" on "ai_messages" ("conversation_id", "created_at");
CREATE INDEX "audit_logs_resource_type_resource_id_created_at_idx" on "audit_logs" ("resource_type", "resource_id", "created_at");
CREATE INDEX "operation_schedules_status_next_run_at_idx" on "operation_schedules" ("status", "next_run_at");
CREATE INDEX "operation_schedule_runs_status_confirmation_expires_at_idx" on "operation_schedule_runs" ("status", "confirmation_expires_at");
CREATE INDEX "user_notifications_user_id_created_at_idx" on "user_notifications" ("user_id", "created_at");
CREATE INDEX "user_notifications_user_id_read_at_idx" on "user_notifications" ("user_id", "read_at");
CREATE INDEX "notification_subscriptions_project_id_stage_idx" on "notification_subscriptions" ("project_id", "stage");
CREATE INDEX "notification_mail_status_available_at_idx" on "notification_mail" ("status", "available_at");
CREATE INDEX "pipeline_triggers_status_next_at_idx" on "pipeline_triggers" ("status", "next_at");
CREATE INDEX "pipeline_trigger_history_pipeline_id_created_at_idx" on "pipeline_trigger_history" ("pipeline_id", "created_at");
CREATE INDEX "ai_failure_incidents_status_updated_at_idx" on "ai_failure_incidents" ("status", "updated_at");
CREATE INDEX "ai_failure_incidents_service_id_environment_id_created_at_idx" on "ai_failure_incidents" ("service_id", "environment_id", "created_at");
CREATE INDEX "monitor_samples_server_id_at_idx" on "monitor_samples" ("server_id", "at");
CREATE INDEX "monitor_samples_at_idx" on "monitor_samples" ("at");
CREATE INDEX "monitor_hosts_next_at_idx" on "monitor_hosts" ("next_at");
CREATE INDEX execution_flow_runs_project_time on execution_flow_runs(project_id, created_at, id);
CREATE INDEX execution_flow_runs_active on execution_flow_runs(status, created_at, id);
CREATE INDEX execution_flow_runs_parent on execution_flow_runs(parent_run_id);
CREATE INDEX execution_graph_triggers_project on execution_graph_triggers(project_id, created_at, id);
CREATE INDEX execution_graph_triggers_due on execution_graph_triggers(enabled, next_at);
CREATE INDEX execution_graph_trigger_events_pending on execution_graph_trigger_events(status, created_at);
CREATE INDEX "artifacts_graph_node_idx" on "artifacts" ("graph_run_id", "graph_node_run_id");
CREATE INDEX "service_source_reviews_scope_idx" on "service_source_reviews" ("service_id", "environment_id", "updated_at");
CREATE INDEX "artifact_sources_repository_commit" on "artifact_sources" ("repository_id", "commit_sha");
CREATE INDEX "project_environment_sets_project_id_archived_at_name_idx" on "project_environment_sets" ("project_id", "archived_at", "name");
CREATE INDEX "artifacts_logical_instance" on "artifacts" ("project_id", "logical_artifact_id", "lifecycle_state");
CREATE INDEX "artifacts_physical_location" on "artifacts" ("physical_key", "lifecycle_state");
CREATE INDEX "artifacts_temporary_root" on "artifacts" ("temporary_root_id", "lifecycle_state");
CREATE INDEX "artifact_cleanup_items_status_available_at_lease_until_idx" on "artifact_cleanup_items" ("status", "available_at", "lease_until");
CREATE INDEX "artifact_cleanup_items_job_id_group_key_idx" on "artifact_cleanup_items" ("job_id", "group_key");
CREATE INDEX "deployment_records_release_scope" on "deployment_records" ("release_scope_key");
CREATE INDEX "deployment_records_server_release_path" on "deployment_records" ("server_id", "release_path_key");
CREATE INDEX "pipeline_runs_service_task" on "pipeline_runs" ("service_id", "task_id");
CREATE INDEX "execution_flow_runs_server_queue" on "execution_flow_runs" ("execution_server_id", "status", "created_at", "id");
CREATE INDEX "task_targets_server_queue" on "task_targets" ("server_id", "execution_queued_at", "status");
CREATE UNIQUE INDEX "operation_graph_version_projection" on "execution_graph_versions" ("graph_id", "operation_plan_version_id");
CREATE INDEX "execution_flow_runs_operation_occurrence" on "execution_flow_runs" ("operation_schedule_run_id");
CREATE INDEX "project_artifact_definitions_service" on "project_artifact_definition_services" ("service_id", "artifact_definition_id");
CREATE INDEX "artifacts_definition_created_at" on "artifacts" ("artifact_definition_id", "created_at");
CREATE INDEX "artifacts_compose_artifact" on "artifacts" ("compose_artifact_id");
CREATE INDEX "execution_flow_workspace_cleanup" on "execution_flow_runs" ("workspace_cleanup_after", "id");
CREATE INDEX tasks_deleted_log_cleanup on tasks (id)
            where deleted_at is not null and log_file_key is not null;
CREATE UNIQUE INDEX ai_providers_single_enabled
            on ai_providers (enabled) where enabled = 1;
CREATE INDEX "ai_proposals_session_order" on "ai_action_proposals" ("conversation_id", "created_at");
CREATE UNIQUE INDEX "services_runtime_name_unique" on "services" ("runtime_name");
CREATE INDEX "audit_logs_history" on "audit_logs" ("created_at", "id");
CREATE INDEX "service_log_due" on "service_log_sources" ("enabled", "next_at");
CREATE INDEX "service_log_entries_source_time" on "service_log_entries" ("source_id", "at", "id");
CREATE INDEX "service_log_entries_time" on "service_log_entries" ("at");
CREATE INDEX "monitor_observations_due" on "service_monitor_observations" ("next_at", "lease_until");
CREATE INDEX "monitor_events_location_time" on "service_monitor_events" ("location_id", "created_at");
CREATE INDEX "monitor_events_time" on "service_monitor_events" ("created_at", "id");
CREATE INDEX "monitor_notices_recipient" on "service_monitor_notices" ("user_id", "read_at");
CREATE INDEX "service_discovery_due" on "service_runtime_discovery" ("next_at");
CREATE UNIQUE INDEX runtime_operations_active on runtime_operations(server_id,type,instance_id) where status='PROCESSING';
CREATE INDEX "runtime_operations_recent" on "runtime_operations" ("server_id", "created_at");
CREATE INDEX "monitor_responses_event" on "service_monitor_responses" ("event_id");
CREATE INDEX "maintenance_windows_end" on "maintenance_windows" ("ended_at", "ends_at");
CREATE INDEX "maintenance_server_windows" on "maintenance_window_servers" ("server_id", "window_id");
CREATE INDEX "monitor_events_outage_locations" on "service_monitor_events" ("host_event_id", "location_id");
CREATE INDEX "config_probe_active" on "configuration_probe_hosts" ("lease_until");
CREATE INDEX "configuration_baselines_due" on "configuration_baselines" ("current_version", "next_at");
CREATE INDEX "configuration_inspections_time" on "configuration_inspections" ("created_at", "id");
CREATE INDEX "configuration_inspections_group_time" on "configuration_inspections" ("group_id", "created_at", "id");
CREATE INDEX "configuration_host_reading_time" on "configuration_host_readings" ("server_id", "field", "sampled_at");
CREATE INDEX "configuration_comparison_first_last" on "configuration_field_comparisons" ("scope_id", "server_id", "reference_key", "field", "matches", "sampled_at");
CREATE INDEX execution_flow_runs_catalog_latest
      on execution_flow_runs(project_id, flow_id, created_at desc, id desc)
      where deleted_at is null and parent_run_id is null;
CREATE INDEX execution_flow_runs_service_host_latest
      on execution_flow_runs(project_id, (cast(json_extract("inputs_json", '$.simplified.serviceId') as text)), (cast(coalesce('1' || "execution_server_id", '0') as text)), created_at desc, id desc)
      where deleted_at is null and (cast(json_extract("inputs_json", '$.simplified.serviceId') as text)) is not null;
CREATE INDEX "service_portal_favorites_service" on "service_portal_favorites" ("service_id");
CREATE INDEX "address_probe_due" on "address_probes" ("enabled", "next_at", "address_id");
CREATE INDEX "address_probe_leases" on "address_probes" ("lease_until", "server_id");
CREATE INDEX "address_probe_history" on "address_probe_samples" ("address_id", "checked_at", "id");
CREATE INDEX "address_probe_expiry" on "address_probe_samples" ("checked_at", "id");
CREATE INDEX "address_probe_recipient_unread" on "address_probe_alert_receipts" ("user_id", "read_at");
CREATE INDEX "address_probe_recipient_time" on "address_probe_alert_receipts" ("user_id", "created_at", "id");
CREATE INDEX "service_version_report_history" on "service_version_reports" ("service_id", "environment_id", "created_at", "id");
CREATE INDEX "config_file_preview_expiry" on "config_file_previews" ("expires_at", "id");
CREATE INDEX "mount_capacity_events_server" on "mount_capacity_events" ("server_id", "created_at");
CREATE INDEX "mount_capacity_notices_user" on "mount_capacity_notices" ("user_id", "read_at");
CREATE INDEX "protection_config_next_at" on "service_protection_configs" ("next_at", "service_id");
CREATE INDEX "protection_config_cleanup_at" on "service_protection_configs" ("cleanup_at", "service_id");
CREATE INDEX "protection_jobs_service" on "service_protection_jobs" ("service_id", "created_at", "task_id");
CREATE INDEX "protection_jobs_copy" on "service_protection_jobs" ("copy_id", "kind");
CREATE INDEX "protection_copy_history" on "service_protection_copies" ("service_id", "created_at", "id");
CREATE INDEX "protection_copy_retention" on "service_protection_copies" ("service_id", "status", "pinned", "created_at");
CREATE INDEX "address_diagnostic_history" on "address_diagnostic_rows" ("address_id", "created_at");
CREATE INDEX "incident_snapshot_host_time" on "incident_snapshots" ("server_id", "started_at");
CREATE INDEX "docker_mount_host_time" on "docker_mount_reports" ("server_id", "started_at");
CREATE INDEX "event_changes_runtime_operations_created_at" on "runtime_operations" ("created_at");
CREATE INDEX "event_changes_task_targets_started_at" on "task_targets" ("started_at");
CREATE INDEX "event_changes_task_targets_finished_at" on "task_targets" ("finished_at");
CREATE INDEX "event_changes_deployment_records_started_at" on "deployment_records" ("started_at");
CREATE INDEX "event_changes_deployment_records_finished_at" on "deployment_records" ("finished_at");
CREATE INDEX "event_changes_operation_schedule_runs_task_id" on "operation_schedule_runs" ("task_id");
CREATE INDEX "event_changes_execution_node_runs_task_id" on "execution_node_runs" ("task_id");
CREATE INDEX "incident_task_history" on "incident_history" ("task_id");
CREATE INDEX "operations_notice_inbox" on "operations_notices" ("user_id", "read_at", "created_at");
CREATE INDEX "external_jobs_wake" on "external_jobs" ("enabled", "wake_at");
CREATE INDEX "external_jobs_service" on "external_jobs" ("service_id");
CREATE INDEX "external_cycle_deadline" on "external_cycles" ("job_id", "state", "deadline");
CREATE INDEX "external_receipt_time" on "external_receipts" ("job_id", "received");
CREATE UNIQUE INDEX container_recreation_owner on container_recreations(engine_id,container_id) where status in ('RUNNING','RESTORING','NEEDS_RECOVERY');
CREATE INDEX "container_recreation_recent" on "container_recreations" ("server_id", "updated_at");
CREATE INDEX "artifacts_rebuild_image" on "artifacts" ("project_id", "rebuilt_from_server_id", "rebuilt_from_image_id");
CREATE INDEX "artifacts_rebuild_parent" on "artifacts" ("rebuilt_from_artifact_id");
CREATE INDEX "image_rebuild_preview_expiry" on "image_rebuild_previews" ("expires_at");
CREATE UNIQUE INDEX "docker_app_transfer_tasks" on "docker_app_transfers" ("task_id");
CREATE INDEX "docker_app_transfer_expiry" on "docker_app_transfers" ("expires_at");
CREATE INDEX "fleet_batch_host" on "docker_fleet_items" ("batch_id", "server_id");
CREATE INDEX "fleet_task" on "docker_fleet_items" ("task_id");
CREATE INDEX "git_source_paths" on "git_source_repos" ("source_id", "full_path");
CREATE UNIQUE INDEX project_git_remote on repositories(project_id,git_instance,git_remote_id) where archived_at is null and git_remote_id is not null;
