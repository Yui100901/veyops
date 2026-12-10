CREATE TABLE address_diagnostic_rows (
    report_id text NOT NULL,
    address_id text NOT NULL,
    location text NOT NULL,
    name text NOT NULL,
    url text NOT NULL,
    revision integer NOT NULL,
    created_at bigint NOT NULL,
    checked_at bigint,
    result_json text
);

CREATE TABLE address_probe_alert_events (
    id text NOT NULL,
    address_id text NOT NULL,
    revision integer NOT NULL,
    kind text NOT NULL,
    level text NOT NULL,
    checked_at bigint NOT NULL,
    address_name text NOT NULL,
    location_name text NOT NULL,
    http_status integer,
    failure_kind text,
    first_failure_at bigint,
    certificate_expires_at bigint
);

CREATE TABLE address_probe_alert_receipts (
    id text NOT NULL,
    event_id text NOT NULL,
    user_id text NOT NULL,
    read_at bigint,
    created_at bigint NOT NULL
);

CREATE TABLE address_probe_alert_state (
    address_id text NOT NULL,
    revision integer NOT NULL,
    checked_at bigint,
    failures integer NOT NULL,
    first_failure_at bigint,
    notified_failure_at bigint,
    notified_cert_expiry bigint
);

CREATE TABLE address_probe_guard (
    id integer NOT NULL,
    next_prune_at bigint NOT NULL
);

CREATE TABLE address_probe_samples (
    id text NOT NULL,
    address_id text NOT NULL,
    revision integer NOT NULL,
    checked_at bigint NOT NULL,
    sample_json text NOT NULL
);

CREATE TABLE address_probe_slots (
    slot integer NOT NULL,
    address_id text,
    server_id text,
    lease text,
    lease_until bigint NOT NULL
);

CREATE TABLE address_probes (
    address_id text NOT NULL,
    revision integer NOT NULL,
    enabled integer NOT NULL,
    server_id text,
    interval_seconds integer NOT NULL,
    failure_threshold integer NOT NULL,
    certificate_days integer NOT NULL,
    next_at bigint NOT NULL,
    lease text,
    lease_until bigint NOT NULL,
    current_json text
);

CREATE TABLE ai_action_proposals (
    id text NOT NULL,
    created_by text NOT NULL,
    action_type text NOT NULL,
    payload_json text NOT NULL,
    preview_json text NOT NULL,
    risk_level text NOT NULL,
    policy_snapshot_json text,
    status text DEFAULT 'PENDING'::text NOT NULL,
    expires_at bigint NOT NULL,
    confirmed_by text,
    confirmed_at bigint,
    task_id text,
    created_at bigint NOT NULL,
    conversation_id text
);

CREATE TABLE ai_conversations (
    id text NOT NULL,
    user_id text NOT NULL,
    title text NOT NULL,
    project_id text,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    permission_mode text DEFAULT 'READ_ONLY'::text NOT NULL,
    resources_json text DEFAULT '[]'::text NOT NULL
);

CREATE TABLE ai_failure_incidents (
    task_id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    revision text NOT NULL,
    status text NOT NULL,
    summary text NOT NULL,
    findings_json text DEFAULT '[]'::text NOT NULL,
    proposal_id text,
    repair_task_id text,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE ai_failure_settings (
    service_id text NOT NULL,
    environment_id text NOT NULL,
    enabled integer NOT NULL,
    component text,
    revision text NOT NULL
);

CREATE TABLE ai_messages (
    id text NOT NULL,
    conversation_id text NOT NULL,
    role text NOT NULL,
    content_json text NOT NULL,
    tool_call_json text,
    created_at bigint NOT NULL
);

CREATE TABLE ai_permission_policies (
    id text NOT NULL,
    scope_type text NOT NULL,
    scope_key text NOT NULL,
    project_id text,
    mode text DEFAULT 'CONFIRM'::text NOT NULL,
    scope_json text DEFAULT '{}'::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT ai_permission_policies_ck_0 CHECK ((mode = ANY (ARRAY['READ_ONLY'::text, 'CONFIRM'::text, 'FULL_CONTROL'::text]))),
    CONSTRAINT ai_permission_policies_ck_1 CHECK ((((scope_type = 'SYSTEM'::text) AND (scope_key = 'system'::text) AND (project_id IS NULL)) OR ((scope_type = 'PROJECT'::text) AND (project_id IS NOT NULL) AND (scope_key = ('project:'::text || project_id)))))
);

CREATE TABLE ai_policy_rules (
    id text NOT NULL,
    policy_id text NOT NULL,
    action_category text NOT NULL,
    effect text NOT NULL,
    target_type text DEFAULT 'ANY'::text NOT NULL,
    target_id text,
    conditions_json text DEFAULT '{}'::text NOT NULL,
    created_at bigint NOT NULL,
    CONSTRAINT ai_policy_rules_ck_0 CHECK ((effect = ANY (ARRAY['ALLOW'::text, 'DENY'::text, 'REQUIRE_CONFIRM'::text])))
);

CREATE TABLE ai_providers (
    id text NOT NULL,
    name text NOT NULL,
    base_url text NOT NULL,
    model text NOT NULL,
    credential_id text,
    timeout_seconds integer DEFAULT 60 NOT NULL,
    enabled integer DEFAULT 1 NOT NULL,
    created_at bigint NOT NULL,
    CONSTRAINT ai_providers_ck_0 CHECK ((enabled = ANY (ARRAY[0, 1])))
);

CREATE TABLE artifact_cleanup_items (
    job_id text NOT NULL,
    instance_id text NOT NULL,
    artifact_id text NOT NULL,
    group_key text NOT NULL,
    action text NOT NULL,
    status text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    cycle_attempts integer DEFAULT 0 NOT NULL,
    reason text,
    available_at bigint,
    lease_id text,
    lease_until bigint,
    updated_at bigint NOT NULL,
    CONSTRAINT artifact_cleanup_items_ck_0 CHECK ((action = ANY (ARRAY['REMOVE'::text, 'DETACH'::text]))),
    CONSTRAINT artifact_cleanup_items_ck_1 CHECK ((status = ANY (ARRAY['PENDING'::text, 'RUNNING'::text, 'RETRY'::text, 'DELETED'::text, 'RETAINED'::text])))
);

CREATE TABLE artifact_cleanup_jobs (
    id text NOT NULL,
    request_key text NOT NULL,
    request_hash text NOT NULL,
    requested_by text,
    authorized_by text,
    created_at bigint NOT NULL
);

CREATE TABLE artifact_sources (
    artifact_id text NOT NULL,
    "position" integer NOT NULL,
    repository_id text NOT NULL,
    commit_sha text NOT NULL,
    git_ref text,
    commit_subject text,
    workspace_run_id text,
    workspace_node_run_id text,
    path text
);

CREATE TABLE artifacts (
    id text NOT NULL,
    project_id text NOT NULL,
    service_id text NOT NULL,
    pipeline_run_id text,
    artifact_type text NOT NULL,
    storage_type text NOT NULL,
    storage_key text NOT NULL,
    server_id text,
    registry_id text,
    image_repository text,
    image_tag text,
    image_digest text,
    checksum text,
    size_bytes bigint,
    source_commit text,
    created_at bigint NOT NULL,
    archive_key text,
    compose_yaml text,
    compose_checksum text,
    pinned_at bigint,
    pruned_at bigint,
    archive_deleted_at bigint,
    archive_image_id text,
    archive_image_platform text,
    artifact_name text,
    artifact_kind text,
    graph_run_id text,
    graph_node_run_id text,
    source_manifest integer,
    logical_artifact_id text,
    physical_json text,
    physical_key text,
    temporary_root_id text,
    environment_set_id text,
    verification_status text,
    verification_reason text,
    verified_by text,
    verified_at bigint,
    lifecycle_state text DEFAULT 'ACTIVE'::text NOT NULL,
    artifact_definition_id text,
    compose_artifact_id text,
    built_image_id text,
    built_image_platform text,
    image_build_recipe text,
    rebuilt_from_artifact_id text,
    rebuilt_from_image_id text,
    rebuilt_from_server_id text
);

CREATE TABLE audit_logs (
    id text NOT NULL,
    actor_type text NOT NULL,
    user_id text,
    action text NOT NULL,
    resource_type text NOT NULL,
    resource_id text,
    request_id text,
    details_json text DEFAULT '{}'::text NOT NULL,
    created_at bigint NOT NULL
);

CREATE TABLE auth_sessions (
    id text NOT NULL,
    user_id text NOT NULL,
    token_hash text NOT NULL,
    expires_at bigint NOT NULL,
    revoked_at bigint,
    created_at bigint NOT NULL
);

CREATE TABLE command_template_versions (
    id text NOT NULL,
    template_id text NOT NULL,
    version integer NOT NULL,
    name text NOT NULL,
    description text NOT NULL,
    command_text text NOT NULL,
    variables_schema_json text NOT NULL,
    timeout_seconds integer NOT NULL,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    CONSTRAINT command_template_versions_version_check CHECK ((version >= 1))
);

CREATE TABLE command_templates (
    id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    command_text text NOT NULL,
    shell_type text DEFAULT 'sh'::text NOT NULL,
    variables_schema_json text DEFAULT '{}'::text NOT NULL,
    risk_level text DEFAULT 'UNKNOWN'::text NOT NULL,
    timeout_seconds integer DEFAULT 300 NOT NULL,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    current_version integer DEFAULT 1 NOT NULL,
    enabled integer DEFAULT 1 NOT NULL,
    CONSTRAINT command_templates_current_version_check CHECK ((current_version >= 1)),
    CONSTRAINT command_templates_enabled_check CHECK ((enabled = ANY (ARRAY[0, 1])))
);

CREATE TABLE config_file_changes (
    id text NOT NULL,
    task_id text NOT NULL,
    preview_id text NOT NULL,
    server_id text NOT NULL,
    restore_of text,
    result text,
    restore_task_id text
);

CREATE TABLE config_file_previews (
    id text NOT NULL,
    owner_id text NOT NULL,
    created_at bigint NOT NULL,
    expires_at bigint NOT NULL,
    path text NOT NULL,
    sensitive integer NOT NULL,
    validation text NOT NULL,
    group_id text,
    reference_server_id text,
    source_digest text NOT NULL,
    encrypted_source text,
    targets_json text NOT NULL,
    task_id text
);

CREATE TABLE configuration_baselines (
    group_id text NOT NULL,
    version integer NOT NULL,
    current_version integer NOT NULL,
    baseline_json text NOT NULL,
    interval_minutes integer,
    next_at bigint
);

CREATE TABLE configuration_field_comparisons (
    scope_id text NOT NULL,
    server_id text NOT NULL,
    reference_key text NOT NULL,
    field text NOT NULL,
    sampled_at bigint NOT NULL,
    matches integer NOT NULL
);

CREATE TABLE configuration_host_readings (
    scope_id text NOT NULL,
    server_id text NOT NULL,
    field text NOT NULL,
    sampled_at bigint NOT NULL,
    value text NOT NULL
);

CREATE TABLE configuration_inspections (
    id text NOT NULL,
    group_id text,
    created_at bigint NOT NULL,
    summary_json text NOT NULL,
    report_json text NOT NULL
);

CREATE TABLE configuration_probe_guard (
    id integer NOT NULL
);

CREATE TABLE configuration_probe_hosts (
    server_id text NOT NULL,
    lease text,
    lease_until bigint NOT NULL,
    identity_key text NOT NULL,
    result_lease text,
    result_identity text,
    completed_at bigint,
    sample_json text
);

CREATE TABLE configuration_schedule_guard (
    id integer NOT NULL,
    owner text,
    expires_at bigint NOT NULL
);

CREATE TABLE container_recreations (
    id text NOT NULL,
    server_id text NOT NULL,
    actor_id text NOT NULL,
    engine_id text NOT NULL,
    container_id text NOT NULL,
    candidate_id text,
    summary_json text NOT NULL,
    fingerprint text NOT NULL,
    status text NOT NULL,
    step text NOT NULL,
    cutover integer NOT NULL,
    lease text,
    message text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE credential_usage_checks (
    credential_id text NOT NULL,
    consumer text NOT NULL,
    stamp text NOT NULL,
    status text NOT NULL,
    checked_at bigint NOT NULL
);

CREATE TABLE credentials (
    id text NOT NULL,
    name text NOT NULL,
    type text NOT NULL,
    ciphertext text NOT NULL,
    nonce text NOT NULL,
    auth_tag text NOT NULL,
    key_version text DEFAULT 'v1'::text NOT NULL,
    metadata_json text DEFAULT '{}'::text NOT NULL,
    status text DEFAULT 'ACTIVE'::text NOT NULL,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT credentials_ck_0 CHECK ((status = ANY (ARRAY['ACTIVE'::text, 'DISABLED'::text])))
);

CREATE TABLE deployment_records (
    id text NOT NULL,
    pipeline_run_id text NOT NULL,
    artifact_id text,
    task_target_id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    server_id text,
    status text NOT NULL,
    release_version text,
    deploy_path text,
    health_status text,
    previous_deployment_id text,
    started_at bigint,
    finished_at bigint,
    release_snapshot_json text,
    rollback_of_deployment_id text,
    activated_at bigint,
    compose_release_json text,
    release_scope_key text,
    release_path_key text,
    health_observed_at bigint
);

CREATE TABLE deployment_target_servers (
    target_id text NOT NULL,
    server_id text NOT NULL,
    sort_order integer DEFAULT 0 NOT NULL
);

CREATE TABLE deployment_targets (
    id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    strategy text DEFAULT 'PARALLEL'::text NOT NULL,
    max_parallel integer DEFAULT 3 NOT NULL,
    failure_policy text DEFAULT 'CONTINUE'::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT deployment_targets_ck_0 CHECK ((strategy = ANY (ARRAY['PARALLEL'::text, 'SEQUENTIAL'::text]))),
    CONSTRAINT deployment_targets_ck_1 CHECK (((max_parallel >= 1) AND (max_parallel <= 32))),
    CONSTRAINT deployment_targets_ck_2 CHECK ((failure_policy = ANY (ARRAY['STOP'::text, 'CONTINUE'::text])))
);

CREATE TABLE docker_app_packages (
    id text NOT NULL,
    name text NOT NULL,
    summary_json text NOT NULL,
    bytes bigint NOT NULL,
    created_at bigint NOT NULL,
    actor_id text NOT NULL,
    signature text NOT NULL
);

CREATE TABLE docker_app_transfer_items (
    plan_id text NOT NULL,
    kind text NOT NULL,
    name text NOT NULL,
    status text NOT NULL,
    detail text NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE docker_app_transfers (
    id text NOT NULL,
    kind text NOT NULL,
    server_id text NOT NULL,
    engine_id text NOT NULL,
    endpoint text NOT NULL,
    actor_id text NOT NULL,
    package_id text NOT NULL,
    request_json text NOT NULL,
    fingerprint text NOT NULL,
    expires_at bigint NOT NULL,
    task_id text
);

CREATE TABLE docker_fleet_batches (
    id text NOT NULL,
    kind text NOT NULL,
    actor text NOT NULL,
    options text NOT NULL,
    created_at bigint NOT NULL,
    expires_at bigint NOT NULL,
    attempt integer NOT NULL
);

CREATE TABLE docker_fleet_items (
    id text NOT NULL,
    batch_id text NOT NULL,
    server_id text NOT NULL,
    name text NOT NULL,
    item_kind text NOT NULL,
    plan text NOT NULL,
    status text NOT NULL,
    message text NOT NULL,
    digest text,
    task_id text,
    attempt integer NOT NULL,
    observed_at bigint NOT NULL
);

CREATE TABLE docker_fleet_pins (
    engine_id text NOT NULL,
    kind text NOT NULL,
    name text NOT NULL,
    actor text NOT NULL,
    created_at bigint NOT NULL
);

CREATE TABLE docker_mount_reports (
    id text NOT NULL,
    server_id text NOT NULL,
    server_name text NOT NULL,
    started_at bigint NOT NULL,
    finished_at bigint,
    status text NOT NULL,
    report_json text
);

CREATE TABLE environment_variables (
    id text NOT NULL,
    environment_id text NOT NULL,
    key text NOT NULL,
    value_text text,
    credential_id text,
    is_secret integer DEFAULT 0 NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at bigint DEFAULT '1000000000000'::bigint NOT NULL,
    updated_at bigint DEFAULT '1000000000000'::bigint NOT NULL,
    CONSTRAINT environment_variables_ck_0 CHECK ((((is_secret = 0) AND (value_text IS NOT NULL) AND (credential_id IS NULL)) OR ((is_secret = 1) AND (value_text IS NULL) AND (credential_id IS NOT NULL))))
);

CREATE TABLE environments (
    id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    slug text NOT NULL,
    environment_type text DEFAULT 'CUSTOM'::text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    repository_env_file text,
    archived_at bigint,
    default_target_selection_json text
);

CREATE TABLE execution_flow_runs (
    id text NOT NULL,
    project_id text NOT NULL,
    graph_id text NOT NULL,
    version integer NOT NULL,
    flow_id text NOT NULL,
    flow_name text NOT NULL,
    created_by text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash text NOT NULL,
    configuration_hash text NOT NULL,
    inputs_json text NOT NULL,
    status text NOT NULL,
    created_at bigint NOT NULL,
    finished_at bigint,
    parent_run_id text,
    task_id text,
    trigger_type text,
    workspace_path text,
    execution_server_id text,
    execution_admitted_at bigint,
    operation_schedule_run_id text,
    workspace_cleanup_after bigint,
    workspace_cleaned_at bigint,
    deleted_at bigint
);

CREATE TABLE execution_graph_source_observations (
    project_id text NOT NULL,
    flow_id text NOT NULL,
    repository_id text NOT NULL,
    ref text NOT NULL,
    commit_sha text NOT NULL,
    sequence integer NOT NULL,
    event_id text,
    last_checked_at bigint NOT NULL
);

CREATE TABLE execution_graph_trigger_event_runs (
    event_id text NOT NULL,
    run_id text NOT NULL
);

CREATE TABLE execution_graph_trigger_events (
    id text NOT NULL,
    trigger_id text NOT NULL,
    event_key text NOT NULL,
    request_hash text NOT NULL,
    input_value text,
    status text NOT NULL,
    run_id text,
    error text,
    created_at bigint NOT NULL,
    finished_at bigint,
    graph_version integer,
    flow_id text,
    rule_revision text,
    resolved_inputs text,
    duplicate_of text
);

CREATE TABLE execution_graph_triggers (
    id text NOT NULL,
    project_id text NOT NULL,
    flow_id text NOT NULL,
    version integer NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    config_json text NOT NULL,
    enabled integer NOT NULL,
    next_at bigint,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    source_checked_at bigint,
    source_error text,
    CONSTRAINT execution_graph_triggers_enabled_check CHECK ((enabled = ANY (ARRAY[0, 1]))),
    CONSTRAINT execution_graph_triggers_kind_check CHECK ((kind = ANY (ARRAY['CRON'::text, 'WEBHOOK'::text, 'API'::text, 'UPSTREAM'::text]))),
    CONSTRAINT execution_graph_triggers_version_check CHECK ((version > 0))
);

CREATE TABLE execution_graph_versions (
    id text NOT NULL,
    graph_id text NOT NULL,
    version integer NOT NULL,
    source_revision integer NOT NULL,
    definition_json text NOT NULL,
    created_at bigint NOT NULL,
    created_by text NOT NULL,
    retired_at bigint,
    operation_plan_version_id text,
    credential_paths_json text,
    CONSTRAINT execution_graph_versions_version_check CHECK ((version >= 1))
);

CREATE TABLE execution_graphs (
    id text NOT NULL,
    project_id text NOT NULL,
    revision integer NOT NULL,
    draft_json text NOT NULL,
    published_version integer,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT execution_graphs_revision_check CHECK ((revision >= 1))
);

CREATE TABLE execution_node_runs (
    id text NOT NULL,
    run_id text NOT NULL,
    node_id text NOT NULL,
    name text NOT NULL,
    node_type text NOT NULL,
    "position" integer NOT NULL,
    status text NOT NULL,
    log text NOT NULL,
    started_at bigint,
    finished_at bigint,
    task_id text,
    child_run_id text,
    output_json text,
    dispatch_json text,
    evidence_json text
);

CREATE TABLE external_cycles (
    job_id text NOT NULL,
    due bigint NOT NULL,
    deadline bigint NOT NULL,
    state text NOT NULL,
    abnormal_at bigint,
    recovered_at bigint
);

CREATE TABLE external_jobs (
    id text NOT NULL,
    service_id text NOT NULL,
    name text NOT NULL,
    cron text NOT NULL,
    zone text NOT NULL,
    grace integer NOT NULL,
    digest text,
    enabled integer NOT NULL,
    next_due bigint NOT NULL,
    wake_at bigint NOT NULL,
    last_received bigint,
    last_success bigint
);

CREATE TABLE external_receipts (
    id text NOT NULL,
    job_id text NOT NULL,
    run_key text,
    planned bigint,
    due bigint,
    result text NOT NULL,
    summary text NOT NULL,
    received bigint NOT NULL
);

CREATE TABLE external_subscriptions (
    job_id text NOT NULL,
    user_id text NOT NULL
);

CREATE TABLE git_source_repos (
    source_id text NOT NULL,
    remote_id text NOT NULL,
    owner text NOT NULL,
    full_path text NOT NULL,
    name text NOT NULL,
    description text NOT NULL,
    web_url text NOT NULL,
    clone_url text NOT NULL,
    default_branch text,
    visibility text NOT NULL,
    archived integer NOT NULL
);

CREATE TABLE git_sources (
    id text NOT NULL,
    name text NOT NULL,
    provider text NOT NULL,
    instance text NOT NULL,
    account text NOT NULL,
    credential_id text,
    share_private integer NOT NULL,
    enabled integer NOT NULL,
    state text NOT NULL,
    last_success bigint,
    started_at bigint,
    sync_id text,
    cache_nonce text
);

CREATE TABLE image_rebuild_previews (
    id text NOT NULL,
    project_id text NOT NULL,
    user_id text NOT NULL,
    plan_json text NOT NULL,
    expires_at bigint NOT NULL,
    task_id text
);

CREATE TABLE incident_cases (
    id text NOT NULL,
    anchor_id text NOT NULL,
    owner_id text,
    revision integer NOT NULL,
    reviewed_at bigint,
    latest_note text NOT NULL,
    latest_task text
);

CREATE TABLE incident_history (
    id text NOT NULL,
    case_id text NOT NULL,
    revision integer NOT NULL,
    action text NOT NULL,
    actor text NOT NULL,
    previous_owner text,
    next_owner text,
    note text NOT NULL,
    task_id text,
    at bigint NOT NULL
);

CREATE TABLE incident_snapshots (
    id text NOT NULL,
    server_id text NOT NULL,
    server_name text NOT NULL,
    started_at bigint NOT NULL,
    finished_at bigint,
    status text NOT NULL,
    data_json text
);

CREATE TABLE interactive_command_inputs (
    id text NOT NULL,
    task_target_id text NOT NULL,
    sequence bigint NOT NULL,
    created_at bigint NOT NULL,
    encrypted_input text NOT NULL
);

CREATE TABLE kysely_migration (
    name character varying(255) NOT NULL,
    "timestamp" character varying(255) NOT NULL
);

CREATE TABLE kysely_migration_lock (
    id character varying(255) NOT NULL,
    is_locked integer DEFAULT 0 NOT NULL
);

CREATE TABLE maintenance_window_servers (
    window_id text NOT NULL,
    server_id text NOT NULL,
    server_name text NOT NULL
);

CREATE TABLE maintenance_windows (
    id text NOT NULL,
    scope_type text NOT NULL,
    scope_id text NOT NULL,
    scope_name text NOT NULL,
    reason text NOT NULL,
    starts_at bigint NOT NULL,
    ends_at bigint NOT NULL,
    ended_at bigint,
    created_at bigint NOT NULL,
    CONSTRAINT maintenance_time_range CHECK ((ends_at > starts_at))
);

CREATE TABLE monitor_hosts (
    server_id text NOT NULL,
    enabled integer NOT NULL,
    interface_name text,
    next_at bigint NOT NULL,
    lease text,
    lease_until bigint NOT NULL,
    failures integer NOT NULL,
    attempt_at bigint,
    sampled_at bigint,
    raw_json text,
    metrics_json text,
    error text
);

CREATE TABLE monitor_samples (
    id text NOT NULL,
    server_id text NOT NULL,
    at bigint NOT NULL,
    raw_json text,
    metrics_json text
);

CREATE TABLE monitor_settings (
    id integer NOT NULL,
    enabled integer NOT NULL,
    interval_seconds integer NOT NULL,
    retention_days integer NOT NULL,
    concurrency integer NOT NULL
);

CREATE TABLE mount_capacity_events (
    id text NOT NULL,
    server_id text NOT NULL,
    mount text NOT NULL,
    kind text NOT NULL,
    used_percent integer NOT NULL,
    available_bytes bigint NOT NULL,
    created_at bigint NOT NULL
);

CREATE TABLE mount_capacity_hosts (
    server_id text NOT NULL,
    used_percent integer DEFAULT 90 NOT NULL,
    consecutive_samples integer DEFAULT 3 NOT NULL,
    state_json text DEFAULT '[]'::text NOT NULL
);

CREATE TABLE mount_capacity_notices (
    id text NOT NULL,
    event_id text NOT NULL,
    user_id text NOT NULL,
    read_at bigint
);

CREATE TABLE notification_events (
    id text NOT NULL,
    task_id text NOT NULL,
    project_id text NOT NULL,
    service_id text,
    environment_id text,
    stage text NOT NULL,
    level text NOT NULL,
    status text NOT NULL,
    summary_json text NOT NULL,
    created_at bigint NOT NULL
);

CREATE TABLE notification_mail (
    id text NOT NULL,
    notification_id text NOT NULL,
    status text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    available_at bigint NOT NULL,
    lease_id text,
    lease_expires_at bigint,
    sent_at bigint,
    error text
);

CREATE TABLE notification_preferences (
    user_id text NOT NULL,
    email text,
    email_enabled integer DEFAULT 0 NOT NULL,
    minimum_level text DEFAULT 'FAILURE'::text NOT NULL,
    verified_at bigint,
    verification_hash text,
    verification_expires_at bigint,
    verification_requested_at bigint,
    verification_attempts integer DEFAULT 0 NOT NULL
);

CREATE TABLE notification_subscriptions (
    user_id text NOT NULL,
    project_id text NOT NULL,
    stage text NOT NULL
);

CREATE TABLE operation_plan_versions (
    id text NOT NULL,
    plan_id text NOT NULL,
    version integer NOT NULL,
    schema_version integer DEFAULT 1 NOT NULL,
    definition_json text NOT NULL,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    CONSTRAINT operation_plan_versions_ck_0 CHECK ((version >= 1))
);

CREATE TABLE operation_plans (
    id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    category text DEFAULT 'CUSTOM'::text NOT NULL,
    enabled integer DEFAULT 1 NOT NULL,
    current_version integer DEFAULT 1 NOT NULL,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT operation_plans_ck_0 CHECK ((enabled = ANY (ARRAY[0, 1]))),
    CONSTRAINT operation_plans_ck_1 CHECK ((current_version >= 1))
);

CREATE TABLE operation_schedule_runs (
    id text NOT NULL,
    schedule_id text NOT NULL,
    scheduled_at bigint NOT NULL,
    triggered_at bigint NOT NULL,
    status text NOT NULL,
    reason text,
    task_id text,
    confirmation_expires_at bigint,
    missed_until bigint,
    snapshot_json text NOT NULL
);

CREATE TABLE operation_schedules (
    id text NOT NULL,
    name text NOT NULL,
    owner_id text NOT NULL,
    kind text NOT NULL,
    source_id text NOT NULL,
    source_version integer NOT NULL,
    config_json text NOT NULL,
    approved_targets_json text NOT NULL,
    status text NOT NULL,
    status_reason text,
    next_run_at bigint,
    revision integer DEFAULT 1 NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE operations_notices (
    id text NOT NULL,
    user_id text NOT NULL,
    event_key text NOT NULL,
    project_id text,
    title text NOT NULL,
    message text NOT NULL,
    href text NOT NULL,
    level text NOT NULL,
    created_at bigint NOT NULL,
    read_at bigint
);

CREATE TABLE pipeline_runs (
    id text NOT NULL,
    task_id text NOT NULL,
    pipeline_id text NOT NULL,
    pipeline_version_id text NOT NULL,
    project_id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    git_ref text NOT NULL,
    commit_sha text NOT NULL,
    build_location_snapshot text NOT NULL,
    artifact_type_snapshot text NOT NULL,
    trigger_type text DEFAULT 'MANUAL'::text NOT NULL,
    created_at bigint NOT NULL,
    target_selection_json text,
    target_id text
);

CREATE TABLE pipeline_trigger_history (
    id text NOT NULL,
    pipeline_id text NOT NULL,
    kind text NOT NULL,
    status text NOT NULL,
    version integer,
    environment_id text,
    branch text,
    commit_sha text,
    mode text,
    task_id text,
    reason text,
    scheduled_at bigint,
    trigger_id text,
    created_at bigint NOT NULL
);

CREATE TABLE pipeline_triggers (
    id text NOT NULL,
    pipeline_id text NOT NULL,
    kind text NOT NULL,
    version integer NOT NULL,
    environment_id text NOT NULL,
    branch text NOT NULL,
    repository_id text NOT NULL,
    owner_id text NOT NULL,
    configuration_hash text NOT NULL,
    repository_hash text NOT NULL,
    timing_json text NOT NULL,
    target_json text,
    mode text NOT NULL,
    build_current integer NOT NULL,
    baseline_sha text,
    status text NOT NULL,
    reason text,
    next_at bigint,
    anchor_at bigint NOT NULL,
    lease_id text,
    lease_until bigint,
    failures integer NOT NULL
);

CREATE TABLE pipeline_versions (
    id text NOT NULL,
    pipeline_id text NOT NULL,
    version integer NOT NULL,
    schema_version integer DEFAULT 1 NOT NULL,
    definition_json text NOT NULL,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    CONSTRAINT pipeline_versions_ck_0 CHECK ((version >= 1))
);

CREATE TABLE pipeline_webhooks (
    pipeline_id text NOT NULL,
    pipeline_version integer NOT NULL,
    configuration_hash text NOT NULL,
    environment_id text NOT NULL,
    secret_credential_id text NOT NULL,
    created_by text NOT NULL,
    branch text NOT NULL,
    repository_key text NOT NULL,
    enabled integer DEFAULT 1 NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    target_selection_json text,
    target_id text,
    follow_mode integer DEFAULT 0 NOT NULL,
    confirmed_mode text DEFAULT 'BUILD_ONLY'::text NOT NULL,
    CONSTRAINT pipeline_webhooks_enabled_check CHECK ((enabled = ANY (ARRAY[0, 1])))
);

CREATE TABLE pipelines (
    id text NOT NULL,
    project_id text NOT NULL,
    service_id text NOT NULL,
    name text NOT NULL,
    enabled integer DEFAULT 1 NOT NULL,
    current_version integer DEFAULT 1 NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT pipelines_ck_0 CHECK ((enabled = ANY (ARRAY[0, 1]))),
    CONSTRAINT pipelines_ck_1 CHECK ((current_version >= 1))
);

CREATE TABLE project_addresses (
    id text NOT NULL,
    project_id text NOT NULL,
    service_id text,
    environment_id text,
    name text NOT NULL,
    url text NOT NULL,
    address_type text DEFAULT 'WEB'::text NOT NULL,
    visibility text DEFAULT 'INTERNAL'::text NOT NULL,
    description text DEFAULT ''::text NOT NULL
);

CREATE TABLE project_artifact_definition_services (
    artifact_definition_id text NOT NULL,
    service_id text NOT NULL
);

CREATE TABLE project_artifact_definitions (
    id text NOT NULL,
    project_id text NOT NULL,
    slug text NOT NULL,
    kind text NOT NULL,
    description text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    relative_path text,
    name text DEFAULT ''::text NOT NULL,
    CONSTRAINT project_artifact_definition_kind CHECK ((kind = ANY (ARRAY['FILE'::text, 'DIRECTORY'::text, 'DOCKER_IMAGE'::text])))
);

CREATE TABLE project_environment_set_variables (
    id text NOT NULL,
    environment_set_id text NOT NULL,
    key text NOT NULL,
    value_text text,
    credential_id text,
    is_secret integer DEFAULT 0 NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT project_environment_set_variables_ck_0 CHECK (((length(key) >= 1) AND (length(key) <= 128))),
    CONSTRAINT project_environment_set_variables_ck_1 CHECK ((((is_secret = 0) AND (value_text IS NOT NULL) AND (credential_id IS NULL)) OR ((is_secret = 1) AND (value_text IS NULL) AND (credential_id IS NOT NULL))))
);

CREATE TABLE project_environment_sets (
    id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    revision integer DEFAULT 1 NOT NULL,
    archived_at bigint,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT project_environment_sets_ck_0 CHECK ((revision >= 1)),
    CONSTRAINT project_environment_sets_ck_1 CHECK (((length(name) >= 1) AND (length(name) <= 100)))
);

CREATE TABLE project_variables (
    id text NOT NULL,
    project_id text NOT NULL,
    key text NOT NULL,
    value_text text,
    credential_id text,
    is_secret integer DEFAULT 0 NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at bigint DEFAULT 0 NOT NULL,
    updated_at bigint DEFAULT 0 NOT NULL,
    CONSTRAINT project_variables_ck_0 CHECK ((((is_secret = 0) AND (value_text IS NOT NULL) AND (credential_id IS NULL)) OR ((is_secret = 1) AND (value_text IS NULL) AND (credential_id IS NOT NULL))))
);

CREATE TABLE projects (
    id text NOT NULL,
    name text NOT NULL,
    slug text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    icon text DEFAULT ''::text NOT NULL,
    tags_json text DEFAULT '[]'::text NOT NULL,
    status text DEFAULT 'ACTIVE'::text NOT NULL,
    created_by text NOT NULL,
    deleted_at bigint,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE registries (
    id text NOT NULL,
    name text NOT NULL,
    registry_url text NOT NULL,
    credential_id text,
    created_at bigint NOT NULL,
    cache_revision integer DEFAULT 0 NOT NULL
);

CREATE TABLE registry_repositories (
    registry_id text NOT NULL,
    repository text NOT NULL
);

CREATE TABLE registry_tags (
    registry_id text NOT NULL,
    repository text NOT NULL,
    tag text NOT NULL,
    page_after text
);

CREATE TABLE release_batch_members (
    run_id text NOT NULL,
    batch_id text NOT NULL,
    server_id text NOT NULL,
    attempt integer NOT NULL,
    previous_id text
);

CREATE TABLE release_batches (
    id text NOT NULL,
    project_id text NOT NULL,
    inputs_json text NOT NULL,
    created_at bigint NOT NULL
);

CREATE TABLE repositories (
    id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    provider text DEFAULT 'CUSTOM'::text NOT NULL,
    clone_url text NOT NULL,
    credential_id text,
    default_branch text DEFAULT 'main'::text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    branch_cache_json text,
    branch_checked_at bigint,
    branch_error text,
    branch_request_id text,
    archived_at bigint,
    git_source_id text,
    git_instance text,
    git_remote_id text
);

CREATE TABLE repository_source_reviews (
    id text NOT NULL,
    project_id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    repository_id text NOT NULL,
    commit_sha text NOT NULL,
    decision text NOT NULL,
    reason text,
    reviewed_by text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT repository_source_reviews_ck_0 CHECK ((decision = ANY (ARRAY['APPROVED'::text, 'REVOKED'::text]))),
    CONSTRAINT repository_source_reviews_ck_1 CHECK ((length(commit_sha) = ANY (ARRAY[40, 64])))
);

CREATE TABLE runtime_change_links (
    operation_id text NOT NULL,
    location_id text NOT NULL,
    service_id text,
    project_id text
);

CREATE TABLE runtime_operations (
    id text NOT NULL,
    server_id text NOT NULL,
    actor_id text NOT NULL,
    type text NOT NULL,
    instance_id text NOT NULL,
    name text NOT NULL,
    action text NOT NULL,
    status text NOT NULL,
    observed text,
    observed_at bigint,
    created_at bigint NOT NULL,
    engine_id text
);

CREATE TABLE saved_targets (
    id text NOT NULL,
    name text NOT NULL,
    tags_json text NOT NULL,
    include_json text NOT NULL,
    exclude_json text NOT NULL,
    revision integer NOT NULL,
    created_by text NOT NULL,
    confirmed_json text,
    confirmed_at bigint
);

CREATE TABLE server_group_members (
    group_id text NOT NULL,
    server_id text NOT NULL,
    created_at bigint NOT NULL,
    sort_order integer DEFAULT 0 NOT NULL
);

CREATE TABLE server_groups (
    id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at bigint NOT NULL
);

CREATE TABLE server_image_inventories (
    server_id text NOT NULL,
    endpoint text NOT NULL,
    observed_at bigint NOT NULL,
    images_json text NOT NULL
);

CREATE TABLE servers (
    id text NOT NULL,
    name text NOT NULL,
    host text NOT NULL,
    port integer DEFAULT 22 NOT NULL,
    username text NOT NULL,
    credential_id text,
    os_type text,
    host_key_fingerprint text,
    status text DEFAULT 'UNKNOWN'::text NOT NULL,
    last_checked_at bigint,
    tags_json text DEFAULT '[]'::text NOT NULL,
    is_active integer DEFAULT 1 NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    automatic_execution_credential_nonce text,
    docker_socket_path text DEFAULT '/var/run/docker.sock'::text NOT NULL,
    CONSTRAINT servers_ck_0 CHECK (((port >= 1) AND (port <= 65535))),
    CONSTRAINT servers_ck_1 CHECK ((is_active = ANY (ARRAY[0, 1])))
);

CREATE TABLE service_addresses (
    id text NOT NULL,
    service_id text NOT NULL,
    name text NOT NULL,
    url text NOT NULL,
    "position" integer NOT NULL,
    binding_server_id text,
    binding_json text,
    CONSTRAINT service_addresses_ck_0 CHECK (("position" >= 0))
);

CREATE TABLE service_compose_templates (
    id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    version integer NOT NULL,
    content text,
    checksum text,
    created_by text NOT NULL,
    created_at bigint NOT NULL,
    CONSTRAINT service_compose_templates_ck_0 CHECK ((version > 0)),
    CONSTRAINT service_compose_templates_ck_1 CHECK ((((content IS NULL) AND (checksum IS NULL)) OR ((content IS NOT NULL) AND (length(checksum) = 64) AND (checksum IS NOT NULL))))
);

CREATE TABLE service_environment_configs (
    id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    target_id text,
    build_location text,
    artifact_type text DEFAULT 'FILE'::text NOT NULL,
    deploy_method text DEFAULT 'FILE'::text NOT NULL,
    working_directory text DEFAULT ''::text NOT NULL,
    build_command text DEFAULT ''::text NOT NULL,
    build_output_path text DEFAULT ''::text NOT NULL,
    dockerfile_path text DEFAULT ''::text NOT NULL,
    docker_context text DEFAULT ''::text NOT NULL,
    deploy_path text DEFAULT ''::text NOT NULL,
    compose_file_path text DEFAULT ''::text NOT NULL,
    compose_project_name text DEFAULT ''::text NOT NULL,
    start_command text DEFAULT ''::text NOT NULL,
    stop_command text DEFAULT ''::text NOT NULL,
    restart_command text DEFAULT ''::text NOT NULL,
    health_check_json text DEFAULT '{}'::text NOT NULL,
    config_json text DEFAULT '{}'::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    release_policy_json text DEFAULT '{}'::text NOT NULL,
    target_selection_json text,
    execution_mode text,
    CONSTRAINT service_environment_configs_ck_0 CHECK (((build_location IS NULL) OR (build_location = ANY (ARRAY['TARGET'::text, 'MANAGER'::text])))),
    CONSTRAINT service_environment_configs_ck_1 CHECK ((artifact_type = ANY (ARRAY['FILE'::text, 'DOCKER_IMAGE'::text]))),
    CONSTRAINT service_environment_configs_ck_2 CHECK ((deploy_method = ANY (ARRAY['FILE'::text, 'DOCKER_COMPOSE'::text])))
);

CREATE TABLE service_environment_variables (
    id text NOT NULL,
    key text NOT NULL,
    value_text text,
    credential_id text,
    is_secret integer DEFAULT 0 NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at bigint DEFAULT '1000000000000'::bigint NOT NULL,
    updated_at bigint DEFAULT '1000000000000'::bigint NOT NULL,
    CONSTRAINT service_environment_variables_next_ck_0 CHECK ((((is_secret = 0) AND (value_text IS NOT NULL) AND (credential_id IS NULL)) OR ((is_secret = 1) AND (value_text IS NULL) AND (credential_id IS NOT NULL))))
);

CREATE TABLE service_log_entries (
    id text NOT NULL,
    source_id text NOT NULL,
    instance_id text NOT NULL,
    instance_name text NOT NULL,
    at bigint NOT NULL,
    stream text NOT NULL,
    message text NOT NULL
);

CREATE TABLE service_log_sources (
    id text NOT NULL,
    monitor_id text NOT NULL,
    project_id text,
    service_id text,
    server_id text NOT NULL,
    type text NOT NULL,
    selector_json text NOT NULL,
    enabled integer NOT NULL,
    monitor_enabled integer NOT NULL,
    alerts_enabled integer NOT NULL,
    removed_at bigint,
    read_from bigint NOT NULL,
    next_at bigint NOT NULL,
    lease text,
    lease_until bigint NOT NULL,
    attempted_at bigint,
    succeeded_at bigint,
    error text
);

CREATE TABLE service_log_streams (
    source_id text NOT NULL,
    instance_id text NOT NULL,
    cursor text NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE service_monitor_deferred (
    location_id text NOT NULL,
    event_id text NOT NULL
);

CREATE TABLE service_monitor_events (
    id text NOT NULL,
    location_id text NOT NULL,
    kind text NOT NULL,
    status text NOT NULL,
    level text NOT NULL,
    message text NOT NULL,
    created_at bigint NOT NULL,
    instances_json text DEFAULT '[]'::text NOT NULL,
    host_event_id text,
    host_recovered_at bigint
);

CREATE TABLE service_monitor_host_outages (
    server_id text NOT NULL,
    event_id text NOT NULL
);

CREATE TABLE service_monitor_notices (
    id text NOT NULL,
    event_id text NOT NULL,
    user_id text NOT NULL,
    read_at bigint,
    delivered_at bigint
);

CREATE TABLE service_monitor_observations (
    location_id text NOT NULL,
    status text NOT NULL,
    checked_at bigint,
    message text NOT NULL,
    instances_json text NOT NULL,
    config_key text NOT NULL,
    next_at bigint NOT NULL,
    lease text,
    lease_until bigint NOT NULL
);

CREATE TABLE service_monitor_responses (
    id text NOT NULL,
    event_id text NOT NULL,
    plan_id text NOT NULL,
    task_id text,
    run_id text,
    created_at bigint NOT NULL
);

CREATE TABLE service_monitors (
    id text NOT NULL,
    name text NOT NULL,
    revision integer NOT NULL,
    project_id text,
    service_id text,
    runtime_name text,
    CONSTRAINT service_monitors_check CHECK ((((project_id IS NULL) AND (service_id IS NULL)) OR ((project_id IS NOT NULL) AND (service_id IS NOT NULL))))
);

CREATE TABLE service_portal_favorites (
    user_id text NOT NULL,
    service_id text NOT NULL
);

CREATE TABLE service_protection_configs (
    service_id text NOT NULL,
    project_id text NOT NULL,
    owner_id text NOT NULL,
    revision integer NOT NULL,
    config_json text NOT NULL,
    next_at bigint,
    cleanup_at bigint NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE service_protection_copies (
    id text NOT NULL,
    service_id text NOT NULL,
    task_id text NOT NULL,
    created_at bigint NOT NULL,
    source_server_id text NOT NULL,
    source_database text NOT NULL,
    storage_server_id text NOT NULL,
    physical_json text NOT NULL,
    vault_json text NOT NULL,
    pinned integer NOT NULL,
    status text NOT NULL,
    last_verified_at bigint,
    delete_task_id text
);

CREATE TABLE service_protection_jobs (
    task_id text NOT NULL,
    service_id text NOT NULL,
    kind text NOT NULL,
    copy_id text,
    snapshot_json text NOT NULL,
    created_at bigint NOT NULL,
    error_code text,
    verified_database text,
    validation_server_id text,
    verified_at bigint
);

CREATE TABLE service_repositories (
    service_id text NOT NULL,
    repository_id text NOT NULL,
    repo_path text DEFAULT '.'::text NOT NULL,
    role text DEFAULT 'SOURCE'::text NOT NULL,
    is_primary integer DEFAULT 0 NOT NULL,
    CONSTRAINT service_repositories_ck_0 CHECK ((is_primary = ANY (ARRAY[0, 1])))
);

CREATE TABLE service_runtime_discovery (
    service_id text NOT NULL,
    server_id text NOT NULL,
    revision integer NOT NULL,
    attempts integer NOT NULL,
    next_at bigint,
    suppressed integer NOT NULL,
    last_error text
);

CREATE TABLE service_source_reviews (
    id text NOT NULL,
    project_id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    commit_sha text NOT NULL,
    decision text NOT NULL,
    reason text,
    reviewed_by text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT service_source_reviews_ck_0 CHECK ((decision = ANY (ARRAY['APPROVED'::text, 'REVOKED'::text]))),
    CONSTRAINT service_source_reviews_ck_1 CHECK ((length(commit_sha) = ANY (ARRAY[40, 64])))
);

CREATE TABLE service_version_observations (
    service_id text NOT NULL,
    environment_id text NOT NULL,
    server_id text NOT NULL,
    scope_key text NOT NULL,
    actual text NOT NULL,
    checked_at bigint NOT NULL
);

CREATE TABLE service_version_reports (
    id text NOT NULL,
    service_id text NOT NULL,
    environment_id text NOT NULL,
    created_at bigint NOT NULL,
    finished_at bigint NOT NULL,
    counts_json text NOT NULL,
    targets_json text NOT NULL
);

CREATE TABLE services (
    id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    slug text NOT NULL,
    service_type text DEFAULT 'API'::text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    default_build_config_json text DEFAULT '{}'::text NOT NULL,
    default_deploy_config_json text DEFAULT '{}'::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    archived_at bigint,
    revision integer DEFAULT 1 NOT NULL,
    runtime_name text,
    log_settings_json text DEFAULT '{"enabled":false,"mode":"DOCKER","serverIds":[]}'::text NOT NULL
);

CREATE TABLE system_settings (
    key text NOT NULL,
    value_json text NOT NULL,
    updated_at bigint NOT NULL
);

CREATE TABLE task_steps (
    id text NOT NULL,
    task_id text NOT NULL,
    task_target_id text,
    execution_target_key text NOT NULL,
    step_key text NOT NULL,
    step_order integer NOT NULL,
    step_type text NOT NULL,
    status text DEFAULT 'PENDING'::text NOT NULL,
    input_json text DEFAULT '{}'::text NOT NULL,
    result_json text,
    exit_code integer,
    started_at bigint,
    finished_at bigint
);

CREATE TABLE task_targets (
    id text NOT NULL,
    task_id text NOT NULL,
    server_id text,
    server_name_snapshot text NOT NULL,
    host_snapshot text NOT NULL,
    status text DEFAULT 'PENDING'::text NOT NULL,
    exit_code integer,
    result_json text,
    started_at bigint,
    finished_at bigint,
    error_summary text,
    port_snapshot integer DEFAULT 22 NOT NULL,
    username_snapshot text DEFAULT ''::text NOT NULL,
    credential_id_snapshot text,
    fingerprint_snapshot text,
    release_scope_key text,
    execution_queued_at bigint
);

CREATE TABLE tasks (
    id text NOT NULL,
    task_type text NOT NULL,
    status text DEFAULT 'PENDING'::text NOT NULL,
    origin text DEFAULT 'USER'::text NOT NULL,
    priority integer DEFAULT 0 NOT NULL,
    created_by text NOT NULL,
    project_id text,
    service_id text,
    environment_id text,
    target_id text,
    operation_plan_version_id text,
    payload_json text NOT NULL,
    result_json text,
    idempotency_key text,
    attempt_count integer DEFAULT 0 NOT NULL,
    max_attempts integer DEFAULT 1 NOT NULL,
    available_at bigint DEFAULT 0 NOT NULL,
    lease_owner text,
    lease_expires_at bigint,
    heartbeat_at bigint,
    cancel_requested_at bigint,
    started_at bigint,
    finished_at bigint,
    log_file_key text,
    log_size_bytes bigint DEFAULT 0 NOT NULL,
    error_summary text,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    release_approved_by text,
    deleted_at bigint
);

CREATE TABLE user_notifications (
    id text NOT NULL,
    event_id text NOT NULL,
    user_id text NOT NULL,
    read_at bigint,
    created_at bigint NOT NULL
);

CREATE TABLE users (
    id text NOT NULL,
    username text NOT NULL,
    password_hash text NOT NULL,
    role text DEFAULT 'VIEWER'::text NOT NULL,
    status text DEFAULT 'ACTIVE'::text NOT NULL,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    must_change_password integer DEFAULT 0 NOT NULL,
    password_change_recommended integer DEFAULT 0 NOT NULL,
    CONSTRAINT users_ck_0 CHECK ((role = ANY (ARRAY['ADMIN'::text, 'OPERATOR'::text, 'VIEWER'::text]))),
    CONSTRAINT users_ck_1 CHECK ((status = ANY (ARRAY['ACTIVE'::text, 'DISABLED'::text]))),
    CONSTRAINT users_must_change_password_check CHECK ((must_change_password = ANY (ARRAY[0, 1]))),
    CONSTRAINT users_password_change_recommended_check CHECK ((password_change_recommended = ANY (ARRAY[0, 1])))
);

INSERT INTO address_probe_guard VALUES (1, 0);

INSERT INTO address_probe_slots VALUES (1, NULL, NULL, NULL, 0);
INSERT INTO address_probe_slots VALUES (2, NULL, NULL, NULL, 0);
INSERT INTO address_probe_slots VALUES (3, NULL, NULL, NULL, 0);
INSERT INTO address_probe_slots VALUES (4, NULL, NULL, NULL, 0);

INSERT INTO configuration_probe_guard VALUES (1);

INSERT INTO configuration_schedule_guard VALUES (1, NULL, 0);

INSERT INTO kysely_migration VALUES ('001_initial', '2000-01-01T00:00:00.000Z');
INSERT INTO kysely_migration VALUES ('002_administrator_password', '2000-01-01T00:00:00.001Z');
INSERT INTO kysely_migration VALUES ('003_pipeline_webhooks', '2000-01-01T00:00:00.002Z');
INSERT INTO kysely_migration VALUES ('004_artifact_archives', '2000-01-01T00:00:00.003Z');
INSERT INTO kysely_migration VALUES ('005_batch_operations', '2000-01-01T00:00:00.004Z');
INSERT INTO kysely_migration VALUES ('006_artifact_deployment', '2000-01-01T00:00:00.005Z');
INSERT INTO kysely_migration VALUES ('007_release_protection', '2000-01-01T00:00:00.006Z');
INSERT INTO kysely_migration VALUES ('008_artifact_retention', '2000-01-01T00:00:00.007Z');
INSERT INTO kysely_migration VALUES ('009_pushed_image_archives', '2000-01-01T00:00:00.008Z');
INSERT INTO kysely_migration VALUES ('010_operation_schedules', '2000-01-01T00:00:00.009Z');
INSERT INTO kysely_migration VALUES ('011_notifications', '2000-01-01T00:00:00.010Z');
INSERT INTO kysely_migration VALUES ('012_direct_deployment_selection', '2000-01-01T00:00:00.011Z');
INSERT INTO kysely_migration VALUES ('013_repository_branch_cache', '2000-01-01T00:00:00.012Z');
INSERT INTO kysely_migration VALUES ('014_pipeline_triggers', '2000-01-01T00:00:00.013Z');
INSERT INTO kysely_migration VALUES ('015_automatic_execution_mode', '2000-01-01T00:00:00.014Z');
INSERT INTO kysely_migration VALUES ('016_ai_failure_handling', '2000-01-01T00:00:00.015Z');
INSERT INTO kysely_migration VALUES ('017_linux_monitoring', '2000-01-01T00:00:00.016Z');
INSERT INTO kysely_migration VALUES ('018_project_execution_graphs', '2000-01-01T00:00:00.017Z');
INSERT INTO kysely_migration VALUES ('019_execution_graph_triggers', '2000-01-01T00:00:00.018Z');
INSERT INTO kysely_migration VALUES ('020_project_variables', '2000-01-01T00:00:00.019Z');
INSERT INTO kysely_migration VALUES ('021_graph_artifact_provenance', '2000-01-01T00:00:00.020Z');
INSERT INTO kysely_migration VALUES ('022_service_source_reviews', '2000-01-01T00:00:00.021Z');
INSERT INTO kysely_migration VALUES ('023_project_resource_lifecycle', '2000-01-01T00:00:00.022Z');
INSERT INTO kysely_migration VALUES ('024_environment_execution_settings', '2000-01-01T00:00:00.023Z');
INSERT INTO kysely_migration VALUES ('025_artifact_source_manifest', '2000-01-01T00:00:00.024Z');
INSERT INTO kysely_migration VALUES ('026_repository_source_reviews', '2000-01-01T00:00:00.025Z');
INSERT INTO kysely_migration VALUES ('027_service_compose_templates', '2000-01-01T00:00:00.026Z');
INSERT INTO kysely_migration VALUES ('028_service_addresses', '2000-01-01T00:00:00.027Z');
INSERT INTO kysely_migration VALUES ('029_project_environment_sets', '2000-01-01T00:00:00.028Z');
INSERT INTO kysely_migration VALUES ('030_graph_node_evidence', '2000-01-01T00:00:00.029Z');
INSERT INTO kysely_migration VALUES ('031_artifact_physical_instances', '2000-01-01T00:00:00.030Z');
INSERT INTO kysely_migration VALUES ('032_artifact_cleanup_jobs', '2000-01-01T00:00:00.031Z');
INSERT INTO kysely_migration VALUES ('033_deployment_release_scope', '2000-01-01T00:00:00.032Z');
INSERT INTO kysely_migration VALUES ('034_initial_password_reminder', '2000-01-01T00:00:00.033Z');
INSERT INTO kysely_migration VALUES ('035_remove_project_dependencies', '2000-01-01T00:00:00.034Z');
INSERT INTO kysely_migration VALUES ('036_graph_trigger_event_snapshots', '2000-01-01T00:00:00.035Z');
INSERT INTO kysely_migration VALUES ('037_execution_graph_source_triggers', '2000-01-01T00:00:00.036Z');
INSERT INTO kysely_migration VALUES ('038_server_automatic_execution', '2000-01-01T00:00:00.037Z');
INSERT INTO kysely_migration VALUES ('039_deployment_health_observation', '2000-01-01T00:00:00.038Z');
INSERT INTO kysely_migration VALUES ('040_release_attempt_scopes', '2000-01-01T00:00:00.039Z');
INSERT INTO kysely_migration VALUES ('041_execution_flow_workspace', '2000-01-01T00:00:00.040Z');
INSERT INTO kysely_migration VALUES ('042_remove_project_views', '2000-01-01T00:00:00.041Z');
INSERT INTO kysely_migration VALUES ('043_execution_server_queue', '2000-01-01T00:00:00.042Z');
INSERT INTO kysely_migration VALUES ('044_shared_server_queue', '2000-01-01T00:00:00.043Z');
INSERT INTO kysely_migration VALUES ('045_interactive_command_inputs', '2000-01-01T00:00:00.044Z');
INSERT INTO kysely_migration VALUES ('047_service_address_bindings', '2000-01-01T00:00:00.045Z');
INSERT INTO kysely_migration VALUES ('048_retire_command_templates', '2000-01-01T00:00:00.046Z');
INSERT INTO kysely_migration VALUES ('049_operation_graph_projections', '2000-01-01T00:00:00.047Z');
INSERT INTO kysely_migration VALUES ('050_upstream_trigger_event_runs', '2000-01-01T00:00:00.048Z');
INSERT INTO kysely_migration VALUES ('051_project_artifact_definitions', '2000-01-01T00:00:00.049Z');
INSERT INTO kysely_migration VALUES ('052_artifact_definition_paths', '2000-01-01T00:00:00.050Z');
INSERT INTO kysely_migration VALUES ('053_artifact_definition_slugs', '2000-01-01T00:00:00.051Z');
INSERT INTO kysely_migration VALUES ('054_execution_workspace_cleanup', '2000-01-01T00:00:00.052Z');
INSERT INTO kysely_migration VALUES ('055_task_run_record_deletion', '2000-01-01T00:00:00.053Z');
INSERT INTO kysely_migration VALUES ('056_single_enabled_ai_provider', '2000-01-01T00:00:00.054Z');
INSERT INTO kysely_migration VALUES ('057_ai_conversation_settings', '2000-01-01T00:00:00.055Z');
INSERT INTO kysely_migration VALUES ('058_ai_proposal_conversation', '2000-01-01T00:00:00.056Z');
INSERT INTO kysely_migration VALUES ('059_server_image_inventory', '2000-01-01T00:00:00.057Z');
INSERT INTO kysely_migration VALUES ('060_service_runtime_identity', '2000-01-01T00:00:00.058Z');
INSERT INTO kysely_migration VALUES ('061_service_log_collection', '2000-01-01T00:00:00.059Z');
INSERT INTO kysely_migration VALUES ('062_registry_browse_cache', '2000-01-01T00:00:00.060Z');
INSERT INTO kysely_migration VALUES ('063_audit_history_order', '2000-01-01T00:00:00.061Z');
INSERT INTO kysely_migration VALUES ('064_service_monitors', '2000-01-01T00:00:00.062Z');
INSERT INTO kysely_migration VALUES ('065_service_runtime_discovery', '2000-01-01T00:00:00.063Z');
INSERT INTO kysely_migration VALUES ('066_runtime_operations', '2000-01-01T00:00:00.064Z');
INSERT INTO kysely_migration VALUES ('067_release_batches', '2000-01-01T00:00:00.065Z');
INSERT INTO kysely_migration VALUES ('068_alarm_handling', '2000-01-01T00:00:00.066Z');
INSERT INTO kysely_migration VALUES ('069_monitor_maintenance', '2000-01-01T00:00:00.067Z');
INSERT INTO kysely_migration VALUES ('070_saved_targets', '2000-01-01T00:00:00.068Z');
INSERT INTO kysely_migration VALUES ('071_configuration_inspections', '2000-01-01T00:00:00.069Z');
INSERT INTO kysely_migration VALUES ('072_delivery_flow_catalog', '2000-01-01T00:00:00.070Z');
INSERT INTO kysely_migration VALUES ('073_portal_favorites', '2000-01-01T00:00:00.071Z');
INSERT INTO kysely_migration VALUES ('074_address_probes', '2000-01-01T00:00:00.072Z');
INSERT INTO kysely_migration VALUES ('075_service_version_checks', '2000-01-01T00:00:00.073Z');
INSERT INTO kysely_migration VALUES ('076_config_file_distribution', '2000-01-01T00:00:00.074Z');
INSERT INTO kysely_migration VALUES ('077_mount_capacity', '2000-01-01T00:00:00.075Z');
INSERT INTO kysely_migration VALUES ('078_service_postgres_protection', '2000-01-01T00:00:00.076Z');
INSERT INTO kysely_migration VALUES ('079_address_diagnostics', '2000-01-01T00:00:00.077Z');
INSERT INTO kysely_migration VALUES ('080_credential_usage_checks', '2000-01-01T00:00:00.078Z');
INSERT INTO kysely_migration VALUES ('081_incident_snapshots', '2000-01-01T00:00:00.079Z');
INSERT INTO kysely_migration VALUES ('082_docker_mount_reports', '2000-01-01T00:00:00.080Z');
INSERT INTO kysely_migration VALUES ('083_runtime_change_links', '2000-01-01T00:00:00.081Z');
INSERT INTO kysely_migration VALUES ('084_incident_collaboration', '2000-01-01T00:00:00.082Z');
INSERT INTO kysely_migration VALUES ('085_external_jobs', '2000-01-01T00:00:00.083Z');
INSERT INTO kysely_migration VALUES ('086_server_docker_socket', '2000-01-01T00:00:00.084Z');
INSERT INTO kysely_migration VALUES ('087_container_recreations', '2000-01-01T00:00:00.085Z');
INSERT INTO kysely_migration VALUES ('088_built_image_identity', '2000-01-01T00:00:00.086Z');
INSERT INTO kysely_migration VALUES ('089_image_rebuild_provenance', '2000-01-01T00:00:00.087Z');
INSERT INTO kysely_migration VALUES ('090_docker_app_transfers', '2000-01-01T00:00:00.088Z');
INSERT INTO kysely_migration VALUES ('091_docker_fleet', '2000-01-01T00:00:00.089Z');
INSERT INTO kysely_migration VALUES ('092_runtime_engine_identity', '2000-01-01T00:00:00.090Z');
INSERT INTO kysely_migration VALUES ('093_git_sources', '2000-01-01T00:00:00.091Z');

INSERT INTO kysely_migration_lock VALUES ('migration_lock', 0);

INSERT INTO monitor_settings VALUES (1, 0, 60, 7, 3);

ALTER TABLE ONLY address_diagnostic_rows
    ADD CONSTRAINT address_diagnostic_key PRIMARY KEY (report_id, location);

ALTER TABLE ONLY address_probe_alert_events
    ADD CONSTRAINT address_probe_alert_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY address_probe_alert_receipts
    ADD CONSTRAINT address_probe_alert_receipts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY address_probe_alert_state
    ADD CONSTRAINT address_probe_alert_state_pkey PRIMARY KEY (address_id);

ALTER TABLE ONLY address_probe_guard
    ADD CONSTRAINT address_probe_guard_pkey PRIMARY KEY (id);

ALTER TABLE ONLY address_probe_alert_receipts
    ADD CONSTRAINT address_probe_receipt_once UNIQUE (event_id, user_id);

ALTER TABLE ONLY address_probe_samples
    ADD CONSTRAINT address_probe_samples_pkey PRIMARY KEY (id);

ALTER TABLE ONLY address_probe_slots
    ADD CONSTRAINT address_probe_slots_pkey PRIMARY KEY (slot);

ALTER TABLE ONLY address_probe_alert_events
    ADD CONSTRAINT address_probe_transition_once UNIQUE (address_id, revision, checked_at, kind);

ALTER TABLE ONLY address_probes
    ADD CONSTRAINT address_probes_pkey PRIMARY KEY (address_id);

ALTER TABLE ONLY ai_action_proposals
    ADD CONSTRAINT ai_action_proposals_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_conversations
    ADD CONSTRAINT ai_conversations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_failure_incidents
    ADD CONSTRAINT ai_failure_incidents_pkey PRIMARY KEY (task_id);

ALTER TABLE ONLY ai_failure_incidents
    ADD CONSTRAINT ai_failure_incidents_uq_0 UNIQUE (proposal_id);

ALTER TABLE ONLY ai_failure_incidents
    ADD CONSTRAINT ai_failure_incidents_uq_1 UNIQUE (repair_task_id);

ALTER TABLE ONLY ai_failure_settings
    ADD CONSTRAINT ai_failure_settings_pk PRIMARY KEY (service_id, environment_id);

ALTER TABLE ONLY ai_messages
    ADD CONSTRAINT ai_messages_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_permission_policies
    ADD CONSTRAINT ai_permission_policies_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_permission_policies
    ADD CONSTRAINT ai_permission_policies_uq_0 UNIQUE (scope_key);

ALTER TABLE ONLY ai_policy_rules
    ADD CONSTRAINT ai_policy_rules_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_providers
    ADD CONSTRAINT ai_providers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY artifact_cleanup_items
    ADD CONSTRAINT artifact_cleanup_items_pk PRIMARY KEY (job_id, instance_id);

ALTER TABLE ONLY artifact_cleanup_jobs
    ADD CONSTRAINT artifact_cleanup_jobs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY artifact_cleanup_jobs
    ADD CONSTRAINT artifact_cleanup_jobs_uq_0 UNIQUE (request_key);

ALTER TABLE ONLY artifact_sources
    ADD CONSTRAINT artifact_sources_pk PRIMARY KEY (artifact_id, "position");

ALTER TABLE ONLY artifacts
    ADD CONSTRAINT artifacts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY audit_logs
    ADD CONSTRAINT audit_logs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY auth_sessions
    ADD CONSTRAINT auth_sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY auth_sessions
    ADD CONSTRAINT auth_sessions_uq_0 UNIQUE (token_hash);

ALTER TABLE ONLY command_template_versions
    ADD CONSTRAINT command_template_version_unique UNIQUE (template_id, version);

ALTER TABLE ONLY command_template_versions
    ADD CONSTRAINT command_template_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY command_templates
    ADD CONSTRAINT command_templates_pkey PRIMARY KEY (id);

ALTER TABLE ONLY config_file_changes
    ADD CONSTRAINT config_file_change_target UNIQUE (task_id, server_id);

ALTER TABLE ONLY config_file_changes
    ADD CONSTRAINT config_file_changes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY config_file_previews
    ADD CONSTRAINT config_file_previews_pkey PRIMARY KEY (id);

ALTER TABLE ONLY config_file_previews
    ADD CONSTRAINT config_file_previews_task_id_key UNIQUE (task_id);

ALTER TABLE ONLY configuration_baselines
    ADD CONSTRAINT configuration_baseline_versions PRIMARY KEY (group_id, version);

ALTER TABLE ONLY configuration_field_comparisons
    ADD CONSTRAINT configuration_field_comparison PRIMARY KEY (scope_id, server_id, reference_key, field, sampled_at);

ALTER TABLE ONLY configuration_host_readings
    ADD CONSTRAINT configuration_host_reading PRIMARY KEY (scope_id, server_id, field, sampled_at);

ALTER TABLE ONLY configuration_inspections
    ADD CONSTRAINT configuration_inspections_pkey PRIMARY KEY (id);

ALTER TABLE ONLY configuration_probe_guard
    ADD CONSTRAINT configuration_probe_guard_pkey PRIMARY KEY (id);

ALTER TABLE ONLY configuration_probe_hosts
    ADD CONSTRAINT configuration_probe_hosts_pkey PRIMARY KEY (server_id);

ALTER TABLE ONLY configuration_schedule_guard
    ADD CONSTRAINT configuration_schedule_guard_pkey PRIMARY KEY (id);

ALTER TABLE ONLY container_recreations
    ADD CONSTRAINT container_recreations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY credential_usage_checks
    ADD CONSTRAINT credential_usage_check_key PRIMARY KEY (credential_id, consumer);

ALTER TABLE ONLY credentials
    ADD CONSTRAINT credentials_pkey PRIMARY KEY (id);

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_pkey PRIMARY KEY (id);

ALTER TABLE ONLY deployment_target_servers
    ADD CONSTRAINT deployment_target_servers_pk PRIMARY KEY (target_id, server_id);

ALTER TABLE ONLY deployment_targets
    ADD CONSTRAINT deployment_targets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY docker_app_transfer_items
    ADD CONSTRAINT docker_app_item_key PRIMARY KEY (plan_id, kind, name);

ALTER TABLE ONLY docker_app_packages
    ADD CONSTRAINT docker_app_packages_pkey PRIMARY KEY (id);

ALTER TABLE ONLY docker_app_transfers
    ADD CONSTRAINT docker_app_transfers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY docker_fleet_batches
    ADD CONSTRAINT docker_fleet_batches_pkey PRIMARY KEY (id);

ALTER TABLE ONLY docker_fleet_items
    ADD CONSTRAINT docker_fleet_items_pkey PRIMARY KEY (id);

ALTER TABLE ONLY docker_mount_reports
    ADD CONSTRAINT docker_mount_reports_pkey PRIMARY KEY (id);

ALTER TABLE ONLY environment_variables
    ADD CONSTRAINT environment_variables_pkey PRIMARY KEY (id);

ALTER TABLE ONLY environment_variables
    ADD CONSTRAINT environment_variables_uq_0 UNIQUE (environment_id, key);

ALTER TABLE ONLY environments
    ADD CONSTRAINT environments_pkey PRIMARY KEY (id);

ALTER TABLE ONLY environments
    ADD CONSTRAINT environments_uq_0 UNIQUE (project_id, slug);

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_project_id_created_by_idempotency_key_key UNIQUE (project_id, created_by, idempotency_key);

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_task_id_key UNIQUE (task_id);

ALTER TABLE ONLY execution_graph_source_observations
    ADD CONSTRAINT execution_graph_source_observations_pkey PRIMARY KEY (project_id, flow_id, repository_id, ref);

ALTER TABLE ONLY execution_graph_trigger_event_runs
    ADD CONSTRAINT execution_graph_trigger_event_run_pk PRIMARY KEY (event_id, run_id);

ALTER TABLE ONLY execution_graph_trigger_event_runs
    ADD CONSTRAINT execution_graph_trigger_event_runs_run_id_key UNIQUE (run_id);

ALTER TABLE ONLY execution_graph_trigger_events
    ADD CONSTRAINT execution_graph_trigger_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY execution_graph_trigger_events
    ADD CONSTRAINT execution_graph_trigger_events_trigger_id_event_key_key UNIQUE (trigger_id, event_key);

ALTER TABLE ONLY execution_graph_triggers
    ADD CONSTRAINT execution_graph_triggers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY execution_graph_versions
    ADD CONSTRAINT execution_graph_versions_graph_id_source_revision_key UNIQUE (graph_id, source_revision);

ALTER TABLE ONLY execution_graph_versions
    ADD CONSTRAINT execution_graph_versions_graph_id_version_key UNIQUE (graph_id, version);

ALTER TABLE ONLY execution_graph_versions
    ADD CONSTRAINT execution_graph_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY execution_graphs
    ADD CONSTRAINT execution_graphs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY execution_graphs
    ADD CONSTRAINT execution_graphs_project_id_id_key UNIQUE (project_id, id);

ALTER TABLE ONLY execution_graphs
    ADD CONSTRAINT execution_graphs_project_id_key UNIQUE (project_id);

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_child_run_id_key UNIQUE (child_run_id);

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_run_id_node_id_key UNIQUE (run_id, node_id);

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_run_id_position_key UNIQUE (run_id, "position");

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_task_id_key UNIQUE (task_id);

ALTER TABLE ONLY external_cycles
    ADD CONSTRAINT external_cycle_identity PRIMARY KEY (job_id, due);

ALTER TABLE ONLY external_jobs
    ADD CONSTRAINT external_jobs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY external_receipts
    ADD CONSTRAINT external_receipts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY external_receipts
    ADD CONSTRAINT external_run_identity UNIQUE (job_id, run_key);

ALTER TABLE ONLY external_subscriptions
    ADD CONSTRAINT external_subscriber PRIMARY KEY (job_id, user_id);

ALTER TABLE ONLY docker_fleet_pins
    ADD CONSTRAINT fleet_pin_key PRIMARY KEY (engine_id, kind, name);

ALTER TABLE ONLY git_source_repos
    ADD CONSTRAINT git_source_repo_pk PRIMARY KEY (source_id, remote_id);

ALTER TABLE ONLY git_sources
    ADD CONSTRAINT git_sources_pkey PRIMARY KEY (id);

ALTER TABLE ONLY image_rebuild_previews
    ADD CONSTRAINT image_rebuild_previews_pkey PRIMARY KEY (id);

ALTER TABLE ONLY incident_history
    ADD CONSTRAINT incident_case_revision UNIQUE (case_id, revision);

ALTER TABLE ONLY incident_cases
    ADD CONSTRAINT incident_cases_anchor_id_key UNIQUE (anchor_id);

ALTER TABLE ONLY incident_cases
    ADD CONSTRAINT incident_cases_pkey PRIMARY KEY (id);

ALTER TABLE ONLY incident_history
    ADD CONSTRAINT incident_history_pkey PRIMARY KEY (id);

ALTER TABLE ONLY incident_snapshots
    ADD CONSTRAINT incident_snapshots_pkey PRIMARY KEY (id);

ALTER TABLE ONLY interactive_command_inputs
    ADD CONSTRAINT interactive_command_inputs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY interactive_command_inputs
    ADD CONSTRAINT interactive_command_inputs_target_sequence UNIQUE (task_target_id, sequence);

ALTER TABLE ONLY kysely_migration_lock
    ADD CONSTRAINT kysely_migration_lock_pkey PRIMARY KEY (id);

ALTER TABLE ONLY kysely_migration
    ADD CONSTRAINT kysely_migration_pkey PRIMARY KEY (name);

ALTER TABLE ONLY maintenance_window_servers
    ADD CONSTRAINT maintenance_window_server PRIMARY KEY (window_id, server_id);

ALTER TABLE ONLY maintenance_windows
    ADD CONSTRAINT maintenance_windows_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_log_entries
    ADD CONSTRAINT monitor_entries_next_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_monitor_notices
    ADD CONSTRAINT monitor_event_recipient UNIQUE (event_id, user_id);

ALTER TABLE ONLY monitor_hosts
    ADD CONSTRAINT monitor_hosts_pkey PRIMARY KEY (server_id);

ALTER TABLE ONLY monitor_samples
    ADD CONSTRAINT monitor_samples_pkey PRIMARY KEY (id);

ALTER TABLE ONLY monitor_settings
    ADD CONSTRAINT monitor_settings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_log_sources
    ADD CONSTRAINT monitor_sources_next_monitor_id_server_id_type_selector_jso_key UNIQUE (monitor_id, server_id, type, selector_json);

ALTER TABLE ONLY service_log_sources
    ADD CONSTRAINT monitor_sources_next_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_log_streams
    ADD CONSTRAINT monitor_streams_next_pkey PRIMARY KEY (source_id, instance_id);

ALTER TABLE ONLY mount_capacity_notices
    ADD CONSTRAINT mount_capacity_event_receipt UNIQUE (event_id, user_id);

ALTER TABLE ONLY mount_capacity_events
    ADD CONSTRAINT mount_capacity_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY mount_capacity_hosts
    ADD CONSTRAINT mount_capacity_hosts_pkey PRIMARY KEY (server_id);

ALTER TABLE ONLY mount_capacity_notices
    ADD CONSTRAINT mount_capacity_notices_pkey PRIMARY KEY (id);

ALTER TABLE ONLY notification_events
    ADD CONSTRAINT notification_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY notification_events
    ADD CONSTRAINT notification_events_uq_0 UNIQUE (task_id, stage);

ALTER TABLE ONLY notification_mail
    ADD CONSTRAINT notification_mail_pkey PRIMARY KEY (id);

ALTER TABLE ONLY notification_mail
    ADD CONSTRAINT notification_mail_uq_0 UNIQUE (notification_id);

ALTER TABLE ONLY notification_preferences
    ADD CONSTRAINT notification_preferences_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY notification_subscriptions
    ADD CONSTRAINT notification_subscriptions_pk PRIMARY KEY (user_id, project_id, stage);

ALTER TABLE ONLY operation_plan_versions
    ADD CONSTRAINT operation_plan_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY operation_plan_versions
    ADD CONSTRAINT operation_plan_versions_uq_0 UNIQUE (plan_id, version);

ALTER TABLE ONLY operation_plans
    ADD CONSTRAINT operation_plans_pkey PRIMARY KEY (id);

ALTER TABLE ONLY operation_schedule_runs
    ADD CONSTRAINT operation_schedule_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY operation_schedule_runs
    ADD CONSTRAINT operation_schedule_runs_uq_0 UNIQUE (schedule_id, scheduled_at);

ALTER TABLE ONLY operation_schedules
    ADD CONSTRAINT operation_schedules_pkey PRIMARY KEY (id);

ALTER TABLE ONLY operations_notices
    ADD CONSTRAINT operations_notice_recipient UNIQUE (event_key, user_id);

ALTER TABLE ONLY operations_notices
    ADD CONSTRAINT operations_notices_pkey PRIMARY KEY (id);

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_uq_0 UNIQUE (task_id);

ALTER TABLE ONLY pipeline_trigger_history
    ADD CONSTRAINT pipeline_trigger_history_pkey PRIMARY KEY (id);

ALTER TABLE ONLY pipeline_trigger_history
    ADD CONSTRAINT pipeline_trigger_history_uq_0 UNIQUE (trigger_id, scheduled_at);

ALTER TABLE ONLY pipeline_triggers
    ADD CONSTRAINT pipeline_triggers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY pipeline_versions
    ADD CONSTRAINT pipeline_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY pipeline_versions
    ADD CONSTRAINT pipeline_versions_uq_0 UNIQUE (pipeline_id, version);

ALTER TABLE ONLY pipeline_webhooks
    ADD CONSTRAINT pipeline_webhooks_pkey PRIMARY KEY (pipeline_id);

ALTER TABLE ONLY pipelines
    ADD CONSTRAINT pipelines_pkey PRIMARY KEY (id);

ALTER TABLE ONLY project_addresses
    ADD CONSTRAINT project_addresses_pkey PRIMARY KEY (id);

ALTER TABLE ONLY project_artifact_definitions
    ADD CONSTRAINT project_artifact_definition_name UNIQUE (project_id, slug);

ALTER TABLE ONLY project_artifact_definition_services
    ADD CONSTRAINT project_artifact_definition_service_pk PRIMARY KEY (artifact_definition_id, service_id);

ALTER TABLE ONLY project_artifact_definitions
    ADD CONSTRAINT project_artifact_definitions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY project_environment_set_variables
    ADD CONSTRAINT project_environment_set_variables_pkey PRIMARY KEY (id);

ALTER TABLE ONLY project_environment_set_variables
    ADD CONSTRAINT project_environment_set_variables_uq_0 UNIQUE (environment_set_id, key);

ALTER TABLE ONLY project_environment_sets
    ADD CONSTRAINT project_environment_sets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY project_variables
    ADD CONSTRAINT project_variables_pkey PRIMARY KEY (id);

ALTER TABLE ONLY project_variables
    ADD CONSTRAINT project_variables_uq_0 UNIQUE (project_id, key);

ALTER TABLE ONLY projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (id);

ALTER TABLE ONLY projects
    ADD CONSTRAINT projects_uq_0 UNIQUE (slug);

ALTER TABLE ONLY registries
    ADD CONSTRAINT registries_pkey PRIMARY KEY (id);

ALTER TABLE ONLY registry_repositories
    ADD CONSTRAINT registry_repository_key PRIMARY KEY (registry_id, repository);

ALTER TABLE ONLY registry_tags
    ADD CONSTRAINT registry_tag_key PRIMARY KEY (registry_id, repository, tag);

ALTER TABLE ONLY release_batch_members
    ADD CONSTRAINT release_batch_member_attempt UNIQUE (batch_id, server_id, attempt);

ALTER TABLE ONLY release_batch_members
    ADD CONSTRAINT release_batch_members_pkey PRIMARY KEY (run_id);

ALTER TABLE ONLY release_batches
    ADD CONSTRAINT release_batches_pkey PRIMARY KEY (id);

ALTER TABLE ONLY repositories
    ADD CONSTRAINT repositories_pkey PRIMARY KEY (id);

ALTER TABLE ONLY repository_source_reviews
    ADD CONSTRAINT repository_source_reviews_pkey PRIMARY KEY (id);

ALTER TABLE ONLY repository_source_reviews
    ADD CONSTRAINT repository_source_reviews_uq_0 UNIQUE (project_id, service_id, environment_id, repository_id, commit_sha);

ALTER TABLE ONLY runtime_change_links
    ADD CONSTRAINT runtime_change_identity PRIMARY KEY (operation_id, location_id);

ALTER TABLE ONLY runtime_operations
    ADD CONSTRAINT runtime_operations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY saved_targets
    ADD CONSTRAINT saved_targets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY server_group_members
    ADD CONSTRAINT server_group_members_pk PRIMARY KEY (group_id, server_id);

ALTER TABLE ONLY server_groups
    ADD CONSTRAINT server_groups_pkey PRIMARY KEY (id);

ALTER TABLE ONLY server_image_inventories
    ADD CONSTRAINT server_image_inventories_pkey PRIMARY KEY (server_id);

ALTER TABLE ONLY servers
    ADD CONSTRAINT servers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_addresses
    ADD CONSTRAINT service_addresses_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_addresses
    ADD CONSTRAINT service_addresses_uq_0 UNIQUE (service_id, "position");

ALTER TABLE ONLY service_compose_templates
    ADD CONSTRAINT service_compose_templates_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_compose_templates
    ADD CONSTRAINT service_compose_templates_uq_0 UNIQUE (service_id, environment_id, version);

ALTER TABLE ONLY service_runtime_discovery
    ADD CONSTRAINT service_discovery_target PRIMARY KEY (service_id, server_id);

ALTER TABLE ONLY service_environment_configs
    ADD CONSTRAINT service_environment_configs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_environment_configs
    ADD CONSTRAINT service_environment_configs_uq_0 UNIQUE (service_id, environment_id);

ALTER TABLE ONLY service_environment_variables
    ADD CONSTRAINT service_environment_variables_next_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_environment_variables
    ADD CONSTRAINT service_environment_variables_next_uq_0 UNIQUE (service_id, environment_id, key);

ALTER TABLE ONLY service_monitor_deferred
    ADD CONSTRAINT service_monitor_deferred_pkey PRIMARY KEY (location_id);

ALTER TABLE ONLY service_monitor_events
    ADD CONSTRAINT service_monitor_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_monitor_host_outages
    ADD CONSTRAINT service_monitor_host_outages_pkey PRIMARY KEY (server_id);

ALTER TABLE ONLY service_monitor_notices
    ADD CONSTRAINT service_monitor_notices_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_monitor_observations
    ADD CONSTRAINT service_monitor_observations_pkey PRIMARY KEY (location_id);

ALTER TABLE ONLY service_monitor_responses
    ADD CONSTRAINT service_monitor_responses_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_monitors
    ADD CONSTRAINT service_monitors_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_monitors
    ADD CONSTRAINT service_monitors_service_id_key UNIQUE (service_id);

ALTER TABLE ONLY service_portal_favorites
    ADD CONSTRAINT service_portal_favorites_pk PRIMARY KEY (user_id, service_id);

ALTER TABLE ONLY service_protection_configs
    ADD CONSTRAINT service_protection_configs_pkey PRIMARY KEY (service_id);

ALTER TABLE ONLY service_protection_copies
    ADD CONSTRAINT service_protection_copies_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_protection_copies
    ADD CONSTRAINT service_protection_copies_task_id_key UNIQUE (task_id);

ALTER TABLE ONLY service_protection_jobs
    ADD CONSTRAINT service_protection_jobs_pkey PRIMARY KEY (task_id);

ALTER TABLE ONLY service_repositories
    ADD CONSTRAINT service_repositories_pk PRIMARY KEY (service_id, repository_id);

ALTER TABLE ONLY service_source_reviews
    ADD CONSTRAINT service_source_reviews_pkey PRIMARY KEY (id);

ALTER TABLE ONLY service_source_reviews
    ADD CONSTRAINT service_source_reviews_uq_0 UNIQUE (project_id, service_id, environment_id, commit_sha);

ALTER TABLE ONLY service_version_observations
    ADD CONSTRAINT service_version_observation_key PRIMARY KEY (service_id, environment_id, server_id, scope_key);

ALTER TABLE ONLY service_version_reports
    ADD CONSTRAINT service_version_reports_pkey PRIMARY KEY (id);

ALTER TABLE ONLY services
    ADD CONSTRAINT services_pkey PRIMARY KEY (id);

ALTER TABLE ONLY services
    ADD CONSTRAINT services_uq_0 UNIQUE (project_id, slug);

ALTER TABLE ONLY system_settings
    ADD CONSTRAINT system_settings_pkey PRIMARY KEY (key);

ALTER TABLE ONLY task_steps
    ADD CONSTRAINT task_steps_pkey PRIMARY KEY (id);

ALTER TABLE ONLY task_steps
    ADD CONSTRAINT task_steps_uq_0 UNIQUE (task_id, execution_target_key, step_key);

ALTER TABLE ONLY task_targets
    ADD CONSTRAINT task_targets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_pkey PRIMARY KEY (id);

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_uq_0 UNIQUE (idempotency_key);

ALTER TABLE ONLY user_notifications
    ADD CONSTRAINT user_notifications_pkey PRIMARY KEY (id);

ALTER TABLE ONLY user_notifications
    ADD CONSTRAINT user_notifications_uq_0 UNIQUE (event_id, user_id);

ALTER TABLE ONLY users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

ALTER TABLE ONLY users
    ADD CONSTRAINT users_uq_0 UNIQUE (username);

CREATE INDEX address_diagnostic_history ON address_diagnostic_rows USING btree (address_id, created_at);

CREATE INDEX address_probe_due ON address_probes USING btree (enabled, next_at, address_id);

CREATE INDEX address_probe_expiry ON address_probe_samples USING btree (checked_at, id);

CREATE INDEX address_probe_history ON address_probe_samples USING btree (address_id, checked_at, id);

CREATE INDEX address_probe_leases ON address_probes USING btree (lease_until, server_id);

CREATE INDEX address_probe_recipient_time ON address_probe_alert_receipts USING btree (user_id, created_at, id);

CREATE INDEX address_probe_recipient_unread ON address_probe_alert_receipts USING btree (user_id, read_at);

CREATE INDEX ai_failure_incidents_service_id_environment_id_created_at_idx ON ai_failure_incidents USING btree (service_id, environment_id, created_at);

CREATE INDEX ai_failure_incidents_status_updated_at_idx ON ai_failure_incidents USING btree (status, updated_at);

CREATE INDEX ai_messages_conversation_id_created_at_idx ON ai_messages USING btree (conversation_id, created_at);

CREATE INDEX ai_proposals_session_order ON ai_action_proposals USING btree (conversation_id, created_at);

CREATE UNIQUE INDEX ai_providers_single_enabled ON ai_providers USING btree (enabled) WHERE (enabled = 1);

CREATE INDEX artifact_cleanup_items_job_id_group_key_idx ON artifact_cleanup_items USING btree (job_id, group_key);

CREATE INDEX artifact_cleanup_items_status_available_at_lease_until_idx ON artifact_cleanup_items USING btree (status, available_at, lease_until);

CREATE INDEX artifact_sources_repository_commit ON artifact_sources USING btree (repository_id, commit_sha);

CREATE INDEX artifacts_compose_artifact ON artifacts USING btree (compose_artifact_id);

CREATE INDEX artifacts_definition_created_at ON artifacts USING btree (artifact_definition_id, created_at);

CREATE INDEX artifacts_graph_node_idx ON artifacts USING btree (graph_run_id, graph_node_run_id);

CREATE INDEX artifacts_logical_instance ON artifacts USING btree (project_id, logical_artifact_id, lifecycle_state);

CREATE INDEX artifacts_physical_location ON artifacts USING btree (physical_key, lifecycle_state);

CREATE INDEX artifacts_rebuild_image ON artifacts USING btree (project_id, rebuilt_from_server_id, rebuilt_from_image_id);

CREATE INDEX artifacts_rebuild_parent ON artifacts USING btree (rebuilt_from_artifact_id);

CREATE INDEX artifacts_service_id_created_at_idx ON artifacts USING btree (service_id, created_at);

CREATE INDEX artifacts_temporary_root ON artifacts USING btree (temporary_root_id, lifecycle_state);

CREATE INDEX audit_logs_history ON audit_logs USING btree (created_at, id);

CREATE INDEX audit_logs_resource_type_resource_id_created_at_idx ON audit_logs USING btree (resource_type, resource_id, created_at);

CREATE INDEX auth_sessions_expires_at_idx ON auth_sessions USING btree (expires_at);

CREATE INDEX config_file_preview_expiry ON config_file_previews USING btree (expires_at, id);

CREATE INDEX config_probe_active ON configuration_probe_hosts USING btree (lease_until);

CREATE INDEX configuration_baselines_due ON configuration_baselines USING btree (current_version, next_at);

CREATE INDEX configuration_comparison_first_last ON configuration_field_comparisons USING btree (scope_id, server_id, reference_key, field, matches, sampled_at);

CREATE INDEX configuration_host_reading_time ON configuration_host_readings USING btree (server_id, field, sampled_at);

CREATE INDEX configuration_inspections_group_time ON configuration_inspections USING btree (group_id, created_at, id);

CREATE INDEX configuration_inspections_time ON configuration_inspections USING btree (created_at, id);

CREATE UNIQUE INDEX container_recreation_owner ON container_recreations USING btree (engine_id, container_id) WHERE (status = ANY (ARRAY['RUNNING'::text, 'RESTORING'::text, 'NEEDS_RECOVERY'::text]));

CREATE INDEX container_recreation_recent ON container_recreations USING btree (server_id, updated_at);

CREATE INDEX deployment_records_release_scope ON deployment_records USING btree (release_scope_key);

CREATE INDEX deployment_records_server_id_started_at_idx ON deployment_records USING btree (server_id, started_at);

CREATE INDEX deployment_records_server_release_path ON deployment_records USING btree (server_id, release_path_key);

CREATE INDEX deployment_records_service_id_environment_id_started_at_idx ON deployment_records USING btree (service_id, environment_id, started_at);

CREATE INDEX deployment_targets_name_idx ON deployment_targets USING btree (name);

CREATE INDEX docker_app_transfer_expiry ON docker_app_transfers USING btree (expires_at);

CREATE UNIQUE INDEX docker_app_transfer_tasks ON docker_app_transfers USING btree (task_id);

CREATE INDEX docker_mount_host_time ON docker_mount_reports USING btree (server_id, started_at);

CREATE INDEX event_changes_deployment_records_finished_at ON deployment_records USING btree (finished_at);

CREATE INDEX event_changes_deployment_records_started_at ON deployment_records USING btree (started_at);

CREATE INDEX event_changes_execution_node_runs_task_id ON execution_node_runs USING btree (task_id);

CREATE INDEX event_changes_operation_schedule_runs_task_id ON operation_schedule_runs USING btree (task_id);

CREATE INDEX event_changes_runtime_operations_created_at ON runtime_operations USING btree (created_at);

CREATE INDEX event_changes_task_targets_finished_at ON task_targets USING btree (finished_at);

CREATE INDEX event_changes_task_targets_started_at ON task_targets USING btree (started_at);

CREATE INDEX execution_flow_runs_active ON execution_flow_runs USING btree (status, created_at, id);

CREATE INDEX execution_flow_runs_catalog_latest ON execution_flow_runs USING btree (project_id, flow_id, created_at DESC, id DESC) WHERE ((deleted_at IS NULL) AND (parent_run_id IS NULL));

CREATE INDEX execution_flow_runs_operation_occurrence ON execution_flow_runs USING btree (operation_schedule_run_id);

CREATE INDEX execution_flow_runs_parent ON execution_flow_runs USING btree (parent_run_id);

CREATE INDEX execution_flow_runs_project_time ON execution_flow_runs USING btree (project_id, created_at, id);

CREATE INDEX execution_flow_runs_server_queue ON execution_flow_runs USING btree (execution_server_id, status, created_at, id);

CREATE INDEX execution_flow_runs_service_host_latest ON execution_flow_runs USING btree (project_id, (((inputs_json)::jsonb #>> '{simplified,serviceId}'::text[])), COALESCE(('1'::text || execution_server_id), '0'::text), created_at DESC, id DESC) WHERE ((deleted_at IS NULL) AND (((inputs_json)::jsonb #>> '{simplified,serviceId}'::text[]) IS NOT NULL));

CREATE INDEX execution_flow_workspace_cleanup ON execution_flow_runs USING btree (workspace_cleanup_after, id);

CREATE INDEX execution_graph_trigger_events_pending ON execution_graph_trigger_events USING btree (status, created_at);

CREATE INDEX execution_graph_triggers_due ON execution_graph_triggers USING btree (enabled, next_at);

CREATE INDEX execution_graph_triggers_project ON execution_graph_triggers USING btree (project_id, created_at, id);

CREATE INDEX external_cycle_deadline ON external_cycles USING btree (job_id, state, deadline);

CREATE INDEX external_jobs_service ON external_jobs USING btree (service_id);

CREATE INDEX external_jobs_wake ON external_jobs USING btree (enabled, wake_at);

CREATE INDEX external_receipt_time ON external_receipts USING btree (job_id, received);

CREATE INDEX fleet_batch_host ON docker_fleet_items USING btree (batch_id, server_id);

CREATE INDEX fleet_task ON docker_fleet_items USING btree (task_id);

CREATE INDEX git_source_paths ON git_source_repos USING btree (source_id, full_path);

CREATE INDEX image_rebuild_preview_expiry ON image_rebuild_previews USING btree (expires_at);

CREATE INDEX incident_snapshot_host_time ON incident_snapshots USING btree (server_id, started_at);

CREATE INDEX incident_task_history ON incident_history USING btree (task_id);

CREATE INDEX maintenance_server_windows ON maintenance_window_servers USING btree (server_id, window_id);

CREATE INDEX maintenance_windows_end ON maintenance_windows USING btree (ended_at, ends_at);

CREATE INDEX monitor_events_location_time ON service_monitor_events USING btree (location_id, created_at);

CREATE INDEX monitor_events_outage_locations ON service_monitor_events USING btree (host_event_id, location_id);

CREATE INDEX monitor_events_time ON service_monitor_events USING btree (created_at, id);

CREATE INDEX monitor_hosts_next_at_idx ON monitor_hosts USING btree (next_at);

CREATE INDEX monitor_notices_recipient ON service_monitor_notices USING btree (user_id, read_at);

CREATE INDEX monitor_observations_due ON service_monitor_observations USING btree (next_at, lease_until);

CREATE INDEX monitor_responses_event ON service_monitor_responses USING btree (event_id);

CREATE INDEX monitor_samples_at_idx ON monitor_samples USING btree (at);

CREATE INDEX monitor_samples_server_id_at_idx ON monitor_samples USING btree (server_id, at);

CREATE INDEX mount_capacity_events_server ON mount_capacity_events USING btree (server_id, created_at);

CREATE INDEX mount_capacity_notices_user ON mount_capacity_notices USING btree (user_id, read_at);

CREATE INDEX notification_mail_status_available_at_idx ON notification_mail USING btree (status, available_at);

CREATE INDEX notification_subscriptions_project_id_stage_idx ON notification_subscriptions USING btree (project_id, stage);

CREATE UNIQUE INDEX operation_graph_version_projection ON execution_graph_versions USING btree (graph_id, operation_plan_version_id);

CREATE INDEX operation_schedule_runs_status_confirmation_expires_at_idx ON operation_schedule_runs USING btree (status, confirmation_expires_at);

CREATE INDEX operation_schedules_status_next_run_at_idx ON operation_schedules USING btree (status, next_run_at);

CREATE INDEX operations_notice_inbox ON operations_notices USING btree (user_id, read_at, created_at);

CREATE INDEX pipeline_runs_service_task ON pipeline_runs USING btree (service_id, task_id);

CREATE INDEX pipeline_trigger_history_pipeline_id_created_at_idx ON pipeline_trigger_history USING btree (pipeline_id, created_at);

CREATE INDEX pipeline_triggers_status_next_at_idx ON pipeline_triggers USING btree (status, next_at);

CREATE INDEX pipelines_project_id_service_id_idx ON pipelines USING btree (project_id, service_id);

CREATE INDEX project_artifact_definitions_service ON project_artifact_definition_services USING btree (service_id, artifact_definition_id);

CREATE INDEX project_environment_sets_project_id_archived_at_name_idx ON project_environment_sets USING btree (project_id, archived_at, name);

CREATE UNIQUE INDEX project_git_remote ON repositories USING btree (project_id, git_instance, git_remote_id) WHERE ((archived_at IS NULL) AND (git_remote_id IS NOT NULL));

CREATE INDEX protection_config_cleanup_at ON service_protection_configs USING btree (cleanup_at, service_id);

CREATE INDEX protection_config_next_at ON service_protection_configs USING btree (next_at, service_id);

CREATE INDEX protection_copy_history ON service_protection_copies USING btree (service_id, created_at, id);

CREATE INDEX protection_copy_retention ON service_protection_copies USING btree (service_id, status, pinned, created_at);

CREATE INDEX protection_jobs_copy ON service_protection_jobs USING btree (copy_id, kind);

CREATE INDEX protection_jobs_service ON service_protection_jobs USING btree (service_id, created_at, task_id);

CREATE INDEX repositories_project_id_idx ON repositories USING btree (project_id);

CREATE UNIQUE INDEX runtime_operations_active ON runtime_operations USING btree (server_id, type, instance_id) WHERE (status = 'PROCESSING'::text);

CREATE INDEX runtime_operations_recent ON runtime_operations USING btree (server_id, created_at);

CREATE INDEX servers_host_port_idx ON servers USING btree (host, port);

CREATE INDEX service_discovery_due ON service_runtime_discovery USING btree (next_at);

CREATE INDEX service_log_due ON service_log_sources USING btree (enabled, next_at);

CREATE INDEX service_log_entries_source_time ON service_log_entries USING btree (source_id, at, id);

CREATE INDEX service_log_entries_time ON service_log_entries USING btree (at);

CREATE INDEX service_portal_favorites_service ON service_portal_favorites USING btree (service_id);

CREATE INDEX service_source_reviews_scope_idx ON service_source_reviews USING btree (service_id, environment_id, updated_at);

CREATE INDEX service_version_report_history ON service_version_reports USING btree (service_id, environment_id, created_at, id);

CREATE UNIQUE INDEX services_runtime_name_unique ON services USING btree (runtime_name);

CREATE INDEX task_targets_server_queue ON task_targets USING btree (server_id, execution_queued_at, status);

CREATE INDEX task_targets_task_id_status_idx ON task_targets USING btree (task_id, status);

CREATE INDEX tasks_created_at_idx ON tasks USING btree (created_at);

CREATE INDEX tasks_deleted_log_cleanup ON tasks USING btree (id) WHERE ((deleted_at IS NOT NULL) AND (log_file_key IS NOT NULL));

CREATE INDEX tasks_lease_expires_at_idx ON tasks USING btree (lease_expires_at);

CREATE INDEX tasks_status_available_at_priority_idx ON tasks USING btree (status, available_at, priority);

CREATE INDEX user_notifications_user_id_created_at_idx ON user_notifications USING btree (user_id, created_at);

CREATE INDEX user_notifications_user_id_read_at_idx ON user_notifications USING btree (user_id, read_at);

ALTER TABLE ONLY address_diagnostic_rows
    ADD CONSTRAINT address_diagnostic_rows_address_id_fkey FOREIGN KEY (address_id) REFERENCES service_addresses(id) ON DELETE CASCADE;

ALTER TABLE ONLY address_probe_alert_events
    ADD CONSTRAINT address_probe_alert_events_address_id_fkey FOREIGN KEY (address_id) REFERENCES service_addresses(id) ON DELETE CASCADE;

ALTER TABLE ONLY address_probe_alert_receipts
    ADD CONSTRAINT address_probe_alert_receipts_event_id_fkey FOREIGN KEY (event_id) REFERENCES address_probe_alert_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY address_probe_alert_receipts
    ADD CONSTRAINT address_probe_alert_receipts_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY address_probe_alert_state
    ADD CONSTRAINT address_probe_alert_state_address_id_fkey FOREIGN KEY (address_id) REFERENCES service_addresses(id) ON DELETE CASCADE;

ALTER TABLE ONLY address_probe_samples
    ADD CONSTRAINT address_probe_samples_address_id_fkey FOREIGN KEY (address_id) REFERENCES service_addresses(id) ON DELETE CASCADE;

ALTER TABLE ONLY address_probes
    ADD CONSTRAINT address_probes_address_id_fkey FOREIGN KEY (address_id) REFERENCES service_addresses(id) ON DELETE CASCADE;

ALTER TABLE ONLY address_probes
    ADD CONSTRAINT address_probes_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id);

ALTER TABLE ONLY ai_action_proposals
    ADD CONSTRAINT ai_action_proposals_confirmed_by_fkey FOREIGN KEY (confirmed_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_action_proposals
    ADD CONSTRAINT ai_action_proposals_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id);

ALTER TABLE ONLY ai_action_proposals
    ADD CONSTRAINT ai_action_proposals_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_action_proposals
    ADD CONSTRAINT ai_action_proposals_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_conversations
    ADD CONSTRAINT ai_conversations_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_conversations
    ADD CONSTRAINT ai_conversations_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_failure_incidents
    ADD CONSTRAINT ai_failure_incidents_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_failure_settings
    ADD CONSTRAINT ai_failure_settings_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_failure_settings
    ADD CONSTRAINT ai_failure_settings_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_messages
    ADD CONSTRAINT ai_messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_permission_policies
    ADD CONSTRAINT ai_permission_policies_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_policy_rules
    ADD CONSTRAINT ai_policy_rules_policy_id_fkey FOREIGN KEY (policy_id) REFERENCES ai_permission_policies(id) ON DELETE RESTRICT;

ALTER TABLE ONLY ai_providers
    ADD CONSTRAINT ai_providers_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY artifact_cleanup_items
    ADD CONSTRAINT artifact_cleanup_items_instance_id_fkey FOREIGN KEY (instance_id) REFERENCES artifacts(id) ON DELETE RESTRICT;

ALTER TABLE ONLY artifact_cleanup_items
    ADD CONSTRAINT artifact_cleanup_items_job_id_fkey FOREIGN KEY (job_id) REFERENCES artifact_cleanup_jobs(id) ON DELETE CASCADE;

ALTER TABLE ONLY artifact_sources
    ADD CONSTRAINT artifact_sources_artifact_id_fkey FOREIGN KEY (artifact_id) REFERENCES artifacts(id) ON DELETE CASCADE;

ALTER TABLE ONLY artifacts
    ADD CONSTRAINT artifacts_artifact_definition_id_fkey FOREIGN KEY (artifact_definition_id) REFERENCES project_artifact_definitions(id) ON DELETE RESTRICT;

ALTER TABLE ONLY artifacts
    ADD CONSTRAINT artifacts_pipeline_run_id_fkey FOREIGN KEY (pipeline_run_id) REFERENCES pipeline_runs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY artifacts
    ADD CONSTRAINT artifacts_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY artifacts
    ADD CONSTRAINT artifacts_registry_id_fkey FOREIGN KEY (registry_id) REFERENCES registries(id) ON DELETE RESTRICT;

ALTER TABLE ONLY artifacts
    ADD CONSTRAINT artifacts_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE RESTRICT;

ALTER TABLE ONLY artifacts
    ADD CONSTRAINT artifacts_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY audit_logs
    ADD CONSTRAINT audit_logs_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY auth_sessions
    ADD CONSTRAINT auth_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY command_template_versions
    ADD CONSTRAINT command_template_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id);

ALTER TABLE ONLY command_template_versions
    ADD CONSTRAINT command_template_versions_template_id_fkey FOREIGN KEY (template_id) REFERENCES command_templates(id);

ALTER TABLE ONLY command_templates
    ADD CONSTRAINT command_templates_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY config_file_changes
    ADD CONSTRAINT config_file_changes_preview_id_fkey FOREIGN KEY (preview_id) REFERENCES config_file_previews(id);

ALTER TABLE ONLY config_file_changes
    ADD CONSTRAINT config_file_changes_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY configuration_baselines
    ADD CONSTRAINT configuration_baselines_group_id_fkey FOREIGN KEY (group_id) REFERENCES server_groups(id) ON DELETE CASCADE;

ALTER TABLE ONLY configuration_probe_hosts
    ADD CONSTRAINT configuration_probe_hosts_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY container_recreations
    ADD CONSTRAINT container_recreations_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY credential_usage_checks
    ADD CONSTRAINT credential_usage_checks_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE CASCADE;

ALTER TABLE ONLY credentials
    ADD CONSTRAINT credentials_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_artifact_id_fkey FOREIGN KEY (artifact_id) REFERENCES artifacts(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_pipeline_run_id_fkey FOREIGN KEY (pipeline_run_id) REFERENCES pipeline_runs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_previous_deployment_id_fkey FOREIGN KEY (previous_deployment_id) REFERENCES deployment_records(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_records
    ADD CONSTRAINT deployment_records_task_target_id_fkey FOREIGN KEY (task_target_id) REFERENCES task_targets(id) ON DELETE RESTRICT;

ALTER TABLE ONLY deployment_target_servers
    ADD CONSTRAINT deployment_target_servers_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY deployment_target_servers
    ADD CONSTRAINT deployment_target_servers_target_id_fkey FOREIGN KEY (target_id) REFERENCES deployment_targets(id) ON DELETE CASCADE;

ALTER TABLE ONLY docker_app_transfer_items
    ADD CONSTRAINT docker_app_transfer_items_plan_id_fkey FOREIGN KEY (plan_id) REFERENCES docker_app_transfers(id) ON DELETE CASCADE;

ALTER TABLE ONLY docker_fleet_items
    ADD CONSTRAINT docker_fleet_items_batch_id_fkey FOREIGN KEY (batch_id) REFERENCES docker_fleet_batches(id) ON DELETE CASCADE;

ALTER TABLE ONLY docker_mount_reports
    ADD CONSTRAINT docker_mount_reports_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY environment_variables
    ADD CONSTRAINT environment_variables_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY environment_variables
    ADD CONSTRAINT environment_variables_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY environments
    ADD CONSTRAINT environments_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_graph_id_version_fkey FOREIGN KEY (graph_id, version) REFERENCES execution_graph_versions(graph_id, version) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_operation_schedule_run_id_fkey FOREIGN KEY (operation_schedule_run_id) REFERENCES operation_schedule_runs(id) ON DELETE SET NULL;

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_parent_run_id_fkey FOREIGN KEY (parent_run_id) REFERENCES execution_flow_runs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_project_id_graph_id_fkey FOREIGN KEY (project_id, graph_id) REFERENCES execution_graphs(project_id, id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_flow_runs
    ADD CONSTRAINT execution_flow_runs_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_source_observations
    ADD CONSTRAINT execution_graph_source_observations_event_id_fkey FOREIGN KEY (event_id) REFERENCES execution_graph_trigger_events(id);

ALTER TABLE ONLY execution_graph_source_observations
    ADD CONSTRAINT execution_graph_source_observations_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id);

ALTER TABLE ONLY execution_graph_source_observations
    ADD CONSTRAINT execution_graph_source_observations_repository_id_fkey FOREIGN KEY (repository_id) REFERENCES repositories(id);

ALTER TABLE ONLY execution_graph_trigger_event_runs
    ADD CONSTRAINT execution_graph_trigger_event_runs_event_id_fkey FOREIGN KEY (event_id) REFERENCES execution_graph_trigger_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY execution_graph_trigger_event_runs
    ADD CONSTRAINT execution_graph_trigger_event_runs_run_id_fkey FOREIGN KEY (run_id) REFERENCES execution_flow_runs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_trigger_events
    ADD CONSTRAINT execution_graph_trigger_events_run_id_fkey FOREIGN KEY (run_id) REFERENCES execution_flow_runs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_trigger_events
    ADD CONSTRAINT execution_graph_trigger_events_trigger_id_fkey FOREIGN KEY (trigger_id) REFERENCES execution_graph_triggers(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_triggers
    ADD CONSTRAINT execution_graph_triggers_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_triggers
    ADD CONSTRAINT execution_graph_triggers_project_id_fkey FOREIGN KEY (project_id) REFERENCES execution_graphs(project_id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_versions
    ADD CONSTRAINT execution_graph_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_versions
    ADD CONSTRAINT execution_graph_versions_graph_id_fkey FOREIGN KEY (graph_id) REFERENCES execution_graphs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graph_versions
    ADD CONSTRAINT execution_graph_versions_operation_plan_version_id_fkey FOREIGN KEY (operation_plan_version_id) REFERENCES operation_plan_versions(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_graphs
    ADD CONSTRAINT execution_graphs_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_child_run_id_fkey FOREIGN KEY (child_run_id) REFERENCES execution_flow_runs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_run_id_fkey FOREIGN KEY (run_id) REFERENCES execution_flow_runs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY execution_node_runs
    ADD CONSTRAINT execution_node_runs_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY external_cycles
    ADD CONSTRAINT external_cycles_job_id_fkey FOREIGN KEY (job_id) REFERENCES external_jobs(id) ON DELETE CASCADE;

ALTER TABLE ONLY external_jobs
    ADD CONSTRAINT external_jobs_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY external_receipts
    ADD CONSTRAINT external_receipts_job_id_fkey FOREIGN KEY (job_id) REFERENCES external_jobs(id) ON DELETE CASCADE;

ALTER TABLE ONLY external_subscriptions
    ADD CONSTRAINT external_subscriptions_job_id_fkey FOREIGN KEY (job_id) REFERENCES external_jobs(id) ON DELETE CASCADE;

ALTER TABLE ONLY external_subscriptions
    ADD CONSTRAINT external_subscriptions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY git_source_repos
    ADD CONSTRAINT git_source_repos_source_id_fkey FOREIGN KEY (source_id) REFERENCES git_sources(id) ON DELETE CASCADE;

ALTER TABLE ONLY git_sources
    ADD CONSTRAINT git_sources_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY image_rebuild_previews
    ADD CONSTRAINT image_rebuild_previews_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY image_rebuild_previews
    ADD CONSTRAINT image_rebuild_previews_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY incident_cases
    ADD CONSTRAINT incident_cases_anchor_id_fkey FOREIGN KEY (anchor_id) REFERENCES service_monitor_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY incident_history
    ADD CONSTRAINT incident_history_case_id_fkey FOREIGN KEY (case_id) REFERENCES incident_cases(id) ON DELETE CASCADE;

ALTER TABLE ONLY incident_snapshots
    ADD CONSTRAINT incident_snapshots_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY interactive_command_inputs
    ADD CONSTRAINT interactive_command_inputs_task_target_id_fkey FOREIGN KEY (task_target_id) REFERENCES task_targets(id) ON DELETE CASCADE;

ALTER TABLE ONLY maintenance_window_servers
    ADD CONSTRAINT maintenance_window_servers_window_id_fkey FOREIGN KEY (window_id) REFERENCES maintenance_windows(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_log_entries
    ADD CONSTRAINT monitor_entries_next_source_id_fkey FOREIGN KEY (source_id) REFERENCES service_log_sources(id) ON DELETE CASCADE;

ALTER TABLE ONLY monitor_hosts
    ADD CONSTRAINT monitor_hosts_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY monitor_samples
    ADD CONSTRAINT monitor_samples_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_log_sources
    ADD CONSTRAINT monitor_sources_next_monitor_id_fkey FOREIGN KEY (monitor_id) REFERENCES service_monitors(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_log_sources
    ADD CONSTRAINT monitor_sources_next_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_log_sources
    ADD CONSTRAINT monitor_sources_next_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_log_sources
    ADD CONSTRAINT monitor_sources_next_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_log_streams
    ADD CONSTRAINT monitor_streams_next_source_id_fkey FOREIGN KEY (source_id) REFERENCES service_log_sources(id) ON DELETE CASCADE;

ALTER TABLE ONLY mount_capacity_events
    ADD CONSTRAINT mount_capacity_events_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY mount_capacity_hosts
    ADD CONSTRAINT mount_capacity_hosts_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY mount_capacity_notices
    ADD CONSTRAINT mount_capacity_notices_event_id_fkey FOREIGN KEY (event_id) REFERENCES mount_capacity_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY mount_capacity_notices
    ADD CONSTRAINT mount_capacity_notices_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY notification_events
    ADD CONSTRAINT notification_events_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY notification_events
    ADD CONSTRAINT notification_events_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY notification_events
    ADD CONSTRAINT notification_events_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY notification_events
    ADD CONSTRAINT notification_events_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY notification_mail
    ADD CONSTRAINT notification_mail_notification_id_fkey FOREIGN KEY (notification_id) REFERENCES user_notifications(id) ON DELETE CASCADE;

ALTER TABLE ONLY notification_preferences
    ADD CONSTRAINT notification_preferences_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY notification_subscriptions
    ADD CONSTRAINT notification_subscriptions_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY notification_subscriptions
    ADD CONSTRAINT notification_subscriptions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY operation_plan_versions
    ADD CONSTRAINT operation_plan_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY operation_plan_versions
    ADD CONSTRAINT operation_plan_versions_plan_id_fkey FOREIGN KEY (plan_id) REFERENCES operation_plans(id) ON DELETE RESTRICT;

ALTER TABLE ONLY operation_plans
    ADD CONSTRAINT operation_plans_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY operation_schedule_runs
    ADD CONSTRAINT operation_schedule_runs_schedule_id_fkey FOREIGN KEY (schedule_id) REFERENCES operation_schedules(id) ON DELETE RESTRICT;

ALTER TABLE ONLY operation_schedule_runs
    ADD CONSTRAINT operation_schedule_runs_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY operation_schedules
    ADD CONSTRAINT operation_schedules_owner_id_fkey FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY operations_notices
    ADD CONSTRAINT operations_notices_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_legacy_target_id_fkey FOREIGN KEY (target_id) REFERENCES deployment_targets(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_pipeline_id_fkey FOREIGN KEY (pipeline_id) REFERENCES pipelines(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_pipeline_version_id_fkey FOREIGN KEY (pipeline_version_id) REFERENCES pipeline_versions(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_runs
    ADD CONSTRAINT pipeline_runs_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_trigger_history
    ADD CONSTRAINT pipeline_trigger_history_pipeline_id_fkey FOREIGN KEY (pipeline_id) REFERENCES pipelines(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_triggers
    ADD CONSTRAINT pipeline_triggers_pipeline_id_fkey FOREIGN KEY (pipeline_id) REFERENCES pipelines(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_versions
    ADD CONSTRAINT pipeline_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_versions
    ADD CONSTRAINT pipeline_versions_pipeline_id_fkey FOREIGN KEY (pipeline_id) REFERENCES pipelines(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_webhooks
    ADD CONSTRAINT pipeline_webhooks_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id);

ALTER TABLE ONLY pipeline_webhooks
    ADD CONSTRAINT pipeline_webhooks_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id);

ALTER TABLE ONLY pipeline_webhooks
    ADD CONSTRAINT pipeline_webhooks_legacy_target_id_fkey FOREIGN KEY (target_id) REFERENCES deployment_targets(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipeline_webhooks
    ADD CONSTRAINT pipeline_webhooks_pipeline_id_fkey FOREIGN KEY (pipeline_id) REFERENCES pipelines(id) ON DELETE CASCADE;

ALTER TABLE ONLY pipeline_webhooks
    ADD CONSTRAINT pipeline_webhooks_secret_credential_id_fkey FOREIGN KEY (secret_credential_id) REFERENCES credentials(id);

ALTER TABLE ONLY pipelines
    ADD CONSTRAINT pipelines_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY pipelines
    ADD CONSTRAINT pipelines_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY project_addresses
    ADD CONSTRAINT project_addresses_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY project_addresses
    ADD CONSTRAINT project_addresses_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY project_addresses
    ADD CONSTRAINT project_addresses_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY project_artifact_definition_services
    ADD CONSTRAINT project_artifact_definition_service_artifact_definition_id_fkey FOREIGN KEY (artifact_definition_id) REFERENCES project_artifact_definitions(id) ON DELETE CASCADE;

ALTER TABLE ONLY project_artifact_definition_services
    ADD CONSTRAINT project_artifact_definition_services_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY project_artifact_definitions
    ADD CONSTRAINT project_artifact_definitions_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY project_environment_set_variables
    ADD CONSTRAINT project_environment_set_variables_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY project_environment_set_variables
    ADD CONSTRAINT project_environment_set_variables_environment_set_id_fkey FOREIGN KEY (environment_set_id) REFERENCES project_environment_sets(id) ON DELETE CASCADE;

ALTER TABLE ONLY project_environment_sets
    ADD CONSTRAINT project_environment_sets_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY project_variables
    ADD CONSTRAINT project_variables_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY project_variables
    ADD CONSTRAINT project_variables_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY projects
    ADD CONSTRAINT projects_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY registries
    ADD CONSTRAINT registries_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY registry_repositories
    ADD CONSTRAINT registry_repositories_registry_id_fkey FOREIGN KEY (registry_id) REFERENCES registries(id) ON DELETE CASCADE;

ALTER TABLE ONLY registry_tags
    ADD CONSTRAINT registry_tag_repository FOREIGN KEY (registry_id, repository) REFERENCES registry_repositories(registry_id, repository) ON DELETE CASCADE;

ALTER TABLE ONLY release_batch_members
    ADD CONSTRAINT release_batch_members_batch_id_fkey FOREIGN KEY (batch_id) REFERENCES release_batches(id) ON DELETE CASCADE;

ALTER TABLE ONLY release_batch_members
    ADD CONSTRAINT release_batch_members_run_id_fkey FOREIGN KEY (run_id) REFERENCES execution_flow_runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY release_batches
    ADD CONSTRAINT release_batches_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY repositories
    ADD CONSTRAINT repositories_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY repositories
    ADD CONSTRAINT repositories_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY repository_source_reviews
    ADD CONSTRAINT repository_source_reviews_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE CASCADE;

ALTER TABLE ONLY repository_source_reviews
    ADD CONSTRAINT repository_source_reviews_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY repository_source_reviews
    ADD CONSTRAINT repository_source_reviews_repository_id_fkey FOREIGN KEY (repository_id) REFERENCES repositories(id) ON DELETE RESTRICT;

ALTER TABLE ONLY repository_source_reviews
    ADD CONSTRAINT repository_source_reviews_reviewed_by_fkey FOREIGN KEY (reviewed_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY repository_source_reviews
    ADD CONSTRAINT repository_source_reviews_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY runtime_change_links
    ADD CONSTRAINT runtime_change_links_operation_id_fkey FOREIGN KEY (operation_id) REFERENCES runtime_operations(id) ON DELETE CASCADE;

ALTER TABLE ONLY runtime_operations
    ADD CONSTRAINT runtime_operations_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY saved_targets
    ADD CONSTRAINT saved_targets_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id);

ALTER TABLE ONLY server_group_members
    ADD CONSTRAINT server_group_members_group_id_fkey FOREIGN KEY (group_id) REFERENCES server_groups(id) ON DELETE CASCADE;

ALTER TABLE ONLY server_group_members
    ADD CONSTRAINT server_group_members_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY server_image_inventories
    ADD CONSTRAINT server_image_inventories_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY servers
    ADD CONSTRAINT servers_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_addresses
    ADD CONSTRAINT service_addresses_binding_server_id_fkey FOREIGN KEY (binding_server_id) REFERENCES servers(id) ON DELETE SET NULL;

ALTER TABLE ONLY service_addresses
    ADD CONSTRAINT service_addresses_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_compose_templates
    ADD CONSTRAINT service_compose_templates_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_compose_templates
    ADD CONSTRAINT service_compose_templates_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_compose_templates
    ADD CONSTRAINT service_compose_templates_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_environment_configs
    ADD CONSTRAINT service_environment_configs_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_environment_configs
    ADD CONSTRAINT service_environment_configs_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_environment_configs
    ADD CONSTRAINT service_environment_configs_target_id_fkey FOREIGN KEY (target_id) REFERENCES deployment_targets(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_environment_variables
    ADD CONSTRAINT service_environment_variables_next_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_environment_variables
    ADD CONSTRAINT service_environment_variables_next_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_environment_variables
    ADD CONSTRAINT service_environment_variables_next_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_monitor_deferred
    ADD CONSTRAINT service_monitor_deferred_event_id_fkey FOREIGN KEY (event_id) REFERENCES service_monitor_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_deferred
    ADD CONSTRAINT service_monitor_deferred_location_id_fkey FOREIGN KEY (location_id) REFERENCES service_log_sources(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_events
    ADD CONSTRAINT service_monitor_events_location_id_fkey FOREIGN KEY (location_id) REFERENCES service_log_sources(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_host_outages
    ADD CONSTRAINT service_monitor_host_outages_event_id_fkey FOREIGN KEY (event_id) REFERENCES service_monitor_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_host_outages
    ADD CONSTRAINT service_monitor_host_outages_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_notices
    ADD CONSTRAINT service_monitor_notices_event_id_fkey FOREIGN KEY (event_id) REFERENCES service_monitor_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_notices
    ADD CONSTRAINT service_monitor_notices_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_observations
    ADD CONSTRAINT service_monitor_observations_location_id_fkey FOREIGN KEY (location_id) REFERENCES service_log_sources(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_responses
    ADD CONSTRAINT service_monitor_responses_event_id_fkey FOREIGN KEY (event_id) REFERENCES service_monitor_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_responses
    ADD CONSTRAINT service_monitor_responses_plan_id_fkey FOREIGN KEY (plan_id) REFERENCES operation_plans(id);

ALTER TABLE ONLY service_monitor_responses
    ADD CONSTRAINT service_monitor_responses_run_id_fkey FOREIGN KEY (run_id) REFERENCES execution_flow_runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitor_responses
    ADD CONSTRAINT service_monitor_responses_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitors
    ADD CONSTRAINT service_monitors_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_monitors
    ADD CONSTRAINT service_monitors_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_portal_favorites
    ADD CONSTRAINT service_portal_favorites_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_portal_favorites
    ADD CONSTRAINT service_portal_favorites_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_protection_configs
    ADD CONSTRAINT service_protection_configs_owner_id_fkey FOREIGN KEY (owner_id) REFERENCES users(id);

ALTER TABLE ONLY service_protection_configs
    ADD CONSTRAINT service_protection_configs_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id);

ALTER TABLE ONLY service_protection_configs
    ADD CONSTRAINT service_protection_configs_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id);

ALTER TABLE ONLY service_protection_copies
    ADD CONSTRAINT service_protection_copies_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id);

ALTER TABLE ONLY service_protection_copies
    ADD CONSTRAINT service_protection_copies_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id);

ALTER TABLE ONLY service_protection_jobs
    ADD CONSTRAINT service_protection_jobs_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id);

ALTER TABLE ONLY service_protection_jobs
    ADD CONSTRAINT service_protection_jobs_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id);

ALTER TABLE ONLY service_repositories
    ADD CONSTRAINT service_repositories_repository_id_fkey FOREIGN KEY (repository_id) REFERENCES repositories(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_repositories
    ADD CONSTRAINT service_repositories_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_runtime_discovery
    ADD CONSTRAINT service_runtime_discovery_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_runtime_discovery
    ADD CONSTRAINT service_runtime_discovery_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_source_reviews
    ADD CONSTRAINT service_source_reviews_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_source_reviews
    ADD CONSTRAINT service_source_reviews_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_source_reviews
    ADD CONSTRAINT service_source_reviews_reviewed_by_fkey FOREIGN KEY (reviewed_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY service_source_reviews
    ADD CONSTRAINT service_source_reviews_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_version_observations
    ADD CONSTRAINT service_version_observations_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_version_observations
    ADD CONSTRAINT service_version_observations_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_version_reports
    ADD CONSTRAINT service_version_reports_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE CASCADE;

ALTER TABLE ONLY service_version_reports
    ADD CONSTRAINT service_version_reports_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE;

ALTER TABLE ONLY services
    ADD CONSTRAINT services_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY task_steps
    ADD CONSTRAINT task_steps_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY task_steps
    ADD CONSTRAINT task_steps_task_target_id_fkey FOREIGN KEY (task_target_id) REFERENCES task_targets(id) ON DELETE RESTRICT;

ALTER TABLE ONLY task_targets
    ADD CONSTRAINT task_targets_credential_id_snapshot_fkey FOREIGN KEY (credential_id_snapshot) REFERENCES credentials(id) ON DELETE RESTRICT;

ALTER TABLE ONLY task_targets
    ADD CONSTRAINT task_targets_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE RESTRICT;

ALTER TABLE ONLY task_targets
    ADD CONSTRAINT task_targets_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE RESTRICT;

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES environments(id) ON DELETE RESTRICT;

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_operation_plan_version_id_fkey FOREIGN KEY (operation_plan_version_id) REFERENCES operation_plan_versions(id) ON DELETE RESTRICT;

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE RESTRICT;

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_service_id_fkey FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE RESTRICT;

ALTER TABLE ONLY tasks
    ADD CONSTRAINT tasks_target_id_fkey FOREIGN KEY (target_id) REFERENCES deployment_targets(id) ON DELETE RESTRICT;

ALTER TABLE ONLY user_notifications
    ADD CONSTRAINT user_notifications_event_id_fkey FOREIGN KEY (event_id) REFERENCES notification_events(id) ON DELETE CASCADE;

ALTER TABLE ONLY user_notifications
    ADD CONSTRAINT user_notifications_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
