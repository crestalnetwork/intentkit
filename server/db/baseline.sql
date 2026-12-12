-- Baseline schema: the state of the Python implementation at Alembic
-- head d4a8c1e6b2f9, minus the legacy memories table, the unused
-- credit_prices/credit_price_logs tables and the Alembic version table.
-- Generated with pg_dump --schema-only; applied only to empty databases.

CREATE TABLE agent_activities (
    id character varying NOT NULL,
    agent_id character varying NOT NULL,
    text character varying NOT NULL,
    images character varying[],
    video character varying,
    link character varying,
    link_meta jsonb,
    post_id character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE agent_data (
    id character varying NOT NULL,
    telegram_id character varying,
    telegram_username character varying,
    telegram_name character varying,
    discord_id character varying,
    discord_username character varying,
    discord_name character varying,
    error_message character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE agent_posts (
    id character varying NOT NULL,
    agent_id character varying NOT NULL,
    title character varying NOT NULL,
    cover character varying,
    markdown character varying NOT NULL,
    slug character varying,
    excerpt character varying,
    tags character varying[],
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE agent_quotas (
    id character varying NOT NULL,
    plan character varying NOT NULL,
    message_count_total bigint NOT NULL,
    message_limit_total bigint NOT NULL,
    message_count_monthly bigint NOT NULL,
    message_limit_monthly bigint NOT NULL,
    message_count_daily bigint NOT NULL,
    message_limit_daily bigint NOT NULL,
    last_message_time timestamp with time zone,
    autonomous_count_total bigint NOT NULL,
    autonomous_limit_total bigint NOT NULL,
    autonomous_count_monthly bigint NOT NULL,
    autonomous_limit_monthly bigint NOT NULL,
    last_autonomous_time timestamp with time zone,
    free_income_daily numeric(22,4) NOT NULL,
    avg_action_cost numeric(22,4) NOT NULL,
    min_action_cost numeric(22,4) NOT NULL,
    max_action_cost numeric(22,4) NOT NULL,
    low_action_cost numeric(22,4) NOT NULL,
    medium_action_cost numeric(22,4) NOT NULL,
    high_action_cost numeric(22,4) NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE agent_tool_data (
    agent_id character varying NOT NULL,
    tool character varying NOT NULL,
    key character varying NOT NULL,
    data jsonb,
    size integer NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE agents (
    id character varying NOT NULL,
    slug character varying(60),
    owner character varying,
    team_id character varying,
    template_id character varying,
    extra_prompt character varying(20000),
    upstream_id character varying,
    upstream_extra jsonb,
    version character varying,
    statistics jsonb,
    assets jsonb,
    account_snapshot jsonb,
    extra jsonb,
    description character varying,
    external_website character varying,
    ticker character varying,
    token_address character varying,
    token_pool character varying,
    fee_percentage numeric(22,4),
    example_intro character varying,
    examples jsonb,
    tags character varying[],
    public_extra jsonb,
    public_info_updated_at timestamp with time zone,
    x402_price double precision,
    visibility integer,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    name character varying,
    picture character varying,
    model character varying NOT NULL,
    tools jsonb,
    search_internet boolean,
    enable_activity boolean,
    enable_post boolean,
    sub_agents jsonb,
    sub_agent_prompt character varying,
    telegram_entrypoint_enabled boolean,
    telegram_entrypoint_prompt character varying,
    telegram_config jsonb,
    discord_entrypoint_enabled boolean,
    discord_config jsonb,
    xmtp_entrypoint_prompt character varying,
    wechat_entrypoint_prompt character varying,
    system_prompt text,
    reasoning_effort character varying,
    skills jsonb
);

CREATE TABLE app_settings (
    key character varying NOT NULL,
    value jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE autonomous_executions (
    id character varying(20) NOT NULL,
    task_id character varying(20) NOT NULL,
    team_id character varying NOT NULL,
    agent_id character varying NOT NULL,
    target_agent_id character varying,
    chat_id character varying NOT NULL,
    message_id character varying NOT NULL,
    trigger character varying NOT NULL,
    triggered_by character varying,
    status character varying NOT NULL,
    error character varying,
    result character varying,
    input_tokens integer NOT NULL,
    output_tokens integer NOT NULL,
    cached_input_tokens integer NOT NULL,
    credit_cost numeric(22,4),
    message_count integer NOT NULL,
    cold_start_cost double precision NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone
);

CREATE TABLE autonomous_tasks (
    id character varying(20) NOT NULL,
    team_id character varying NOT NULL,
    target_agent_id character varying,
    created_by character varying,
    name character varying,
    description character varying,
    cron character varying NOT NULL,
    prompt character varying NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    status character varying,
    next_run_time timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE chat_messages (
    id character varying NOT NULL,
    agent_id character varying NOT NULL,
    chat_id character varying NOT NULL,
    user_id character varying,
    author_id character varying NOT NULL,
    author_type character varying NOT NULL,
    model character varying,
    thread_type character varying,
    reply_to character varying,
    message character varying NOT NULL,
    attachments jsonb,
    tool_calls jsonb,
    input_tokens integer NOT NULL,
    output_tokens integer NOT NULL,
    cached_input_tokens integer NOT NULL,
    time_cost double precision NOT NULL,
    credit_event_id character varying,
    credit_cost numeric(22,4),
    cold_start_cost double precision NOT NULL,
    thinking character varying,
    app_id character varying,
    error_type character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE chat_tool_data (
    chat_id character varying NOT NULL,
    tool character varying NOT NULL,
    key character varying NOT NULL,
    agent_id character varying NOT NULL,
    data jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE chats (
    id character varying NOT NULL,
    agent_id character varying NOT NULL,
    user_id character varying NOT NULL,
    rounds integer NOT NULL,
    summary character varying NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE credit_accounts (
    id character varying NOT NULL,
    owner_type character varying NOT NULL,
    owner_id character varying NOT NULL,
    free_quota numeric(22,4) NOT NULL,
    refill_amount numeric(22,4) NOT NULL,
    free_credits numeric(22,4) NOT NULL,
    reward_credits numeric(22,4) NOT NULL,
    credits numeric(22,4) NOT NULL,
    income_at timestamp with time zone,
    expense_at timestamp with time zone,
    last_event_id character varying,
    total_income numeric(22,4) NOT NULL,
    total_free_income numeric(22,4) NOT NULL,
    total_reward_income numeric(22,4) NOT NULL,
    total_permanent_income numeric(22,4) NOT NULL,
    total_expense numeric(22,4) NOT NULL,
    total_free_expense numeric(22,4) NOT NULL,
    total_reward_expense numeric(22,4) NOT NULL,
    total_permanent_expense numeric(22,4) NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE credit_events (
    id character varying NOT NULL,
    account_id character varying NOT NULL,
    event_type character varying NOT NULL,
    user_id character varying,
    team_id character varying,
    upstream_type character varying NOT NULL,
    upstream_tx_id character varying NOT NULL,
    agent_id character varying,
    agent_wallet_address character varying,
    start_message_id character varying,
    message_id character varying,
    model character varying,
    tool_call_id character varying,
    tool_name character varying,
    direction character varying NOT NULL,
    total_amount numeric(22,4) NOT NULL,
    credit_type character varying NOT NULL,
    credit_types character varying[],
    balance_after numeric(22,4),
    base_amount numeric(22,4) NOT NULL,
    base_discount_amount numeric(22,4),
    base_original_amount numeric(22,4),
    base_llm_amount numeric(22,4),
    base_tool_amount numeric(22,4),
    base_free_amount numeric(22,4),
    base_reward_amount numeric(22,4),
    base_permanent_amount numeric(22,4),
    fee_platform_amount numeric(22,4),
    fee_platform_free_amount numeric(22,4),
    fee_platform_reward_amount numeric(22,4),
    fee_platform_permanent_amount numeric(22,4),
    fee_dev_account character varying,
    fee_dev_amount numeric(22,4),
    fee_dev_free_amount numeric(22,4),
    fee_dev_reward_amount numeric(22,4),
    fee_dev_permanent_amount numeric(22,4),
    fee_agent_account character varying,
    fee_agent_amount numeric(22,4),
    fee_agent_free_amount numeric(22,4),
    fee_agent_reward_amount numeric(22,4),
    fee_agent_permanent_amount numeric(22,4),
    free_amount numeric(22,4),
    reward_amount numeric(22,4),
    permanent_amount numeric(22,4),
    note character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE credit_transactions (
    id character varying NOT NULL,
    account_id character varying NOT NULL,
    event_id character varying NOT NULL,
    tx_type character varying NOT NULL,
    credit_debit character varying NOT NULL,
    change_amount numeric(22,4) NOT NULL,
    free_amount numeric(22,4) NOT NULL,
    reward_amount numeric(22,4) NOT NULL,
    permanent_amount numeric(22,4) NOT NULL,
    credit_type character varying NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE memory_entries (
    id character varying NOT NULL,
    agent_id character varying NOT NULL,
    scope character varying NOT NULL,
    scope_key character varying NOT NULL,
    topic character varying NOT NULL,
    claim text NOT NULL,
    evidence text DEFAULT ''::text NOT NULL,
    user_stated boolean DEFAULT false NOT NULL,
    status character varying DEFAULT 'active'::character varying NOT NULL,
    source_user character varying DEFAULT ''::character varying NOT NULL,
    source_chat character varying DEFAULT ''::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE memory_summaries (
    id character varying NOT NULL,
    agent_id character varying NOT NULL,
    scope character varying NOT NULL,
    scope_key character varying NOT NULL,
    topic character varying NOT NULL,
    constraints jsonb DEFAULT '[]'::jsonb NOT NULL,
    summary text DEFAULT ''::text NOT NULL,
    open_questions jsonb DEFAULT '[]'::jsonb NOT NULL,
    synthesized_at timestamp with time zone DEFAULT now() NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE share_links (
    id character varying NOT NULL,
    target_type character varying NOT NULL,
    target_id character varying NOT NULL,
    agent_id character varying NOT NULL,
    user_id character varying,
    team_id character varying,
    view_count integer DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL
);

CREATE TABLE team_activity_feed (
    team_id character varying NOT NULL,
    activity_id character varying NOT NULL,
    agent_id character varying NOT NULL,
    created_at timestamp with time zone NOT NULL
);

CREATE TABLE team_channel_chats (
    channel_type character varying NOT NULL,
    chat_id character varying NOT NULL,
    team_id character varying NOT NULL,
    chat_name character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE team_channel_data (
    team_id character varying NOT NULL,
    channel_type character varying NOT NULL,
    data jsonb
);

CREATE TABLE team_channels (
    team_id character varying NOT NULL,
    channel_type character varying NOT NULL,
    enabled boolean NOT NULL,
    config jsonb,
    owner_id character varying,
    created_by character varying NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE team_invites (
    id character varying NOT NULL,
    team_id character varying NOT NULL,
    code character varying NOT NULL,
    invited_by character varying NOT NULL,
    role character varying NOT NULL,
    max_uses integer,
    use_count integer NOT NULL,
    expires_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE team_links (
    id character varying NOT NULL,
    team_id character varying NOT NULL,
    app character varying NOT NULL,
    connected_account_id character varying NOT NULL,
    status character varying NOT NULL,
    account_label character varying,
    created_by character varying NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    level character varying DEFAULT 'team'::character varying NOT NULL,
    user_id character varying
);

CREATE TABLE team_members (
    team_id character varying NOT NULL,
    user_id character varying NOT NULL,
    role character varying NOT NULL,
    joined_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE team_post_feed (
    team_id character varying NOT NULL,
    post_id character varying NOT NULL,
    agent_id character varying NOT NULL,
    created_at timestamp with time zone NOT NULL
);

CREATE TABLE team_skills (
    id character varying NOT NULL,
    team_id character varying NOT NULL,
    name character varying NOT NULL,
    description character varying NOT NULL,
    content text NOT NULL,
    lead_enabled boolean DEFAULT false NOT NULL,
    created_by character varying NOT NULL,
    updated_by character varying NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE team_subscriptions (
    team_id character varying NOT NULL,
    agent_id character varying NOT NULL,
    subscribed_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE team_wallets (
    id character varying NOT NULL,
    team_id character varying NOT NULL,
    name character varying NOT NULL,
    wallet_provider character varying NOT NULL,
    default_network_id character varying,
    evm_wallet_address character varying,
    solana_wallet_address character varying,
    wallet_data character varying,
    weekly_spending_limit double precision,
    created_by character varying NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE teams (
    id character varying NOT NULL,
    name character varying NOT NULL,
    avatar character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    default_channel character varying,
    default_channel_chat_id character varying,
    plan character varying DEFAULT 'none'::character varying NOT NULL,
    public_agent_limit integer DEFAULT 1 NOT NULL,
    plan_expires_at timestamp with time zone,
    next_credit_issue_at timestamp with time zone,
    lead_agent jsonb,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    created_by character varying
);

CREATE TABLE templates (
    id character varying NOT NULL,
    owner character varying,
    team_id character varying,
    description character varying,
    name character varying(50),
    picture character varying,
    model character varying NOT NULL,
    tools jsonb,
    search_internet boolean,
    enable_activity boolean,
    enable_post boolean,
    sub_agents jsonb,
    sub_agent_prompt character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    system_prompt text,
    reasoning_effort character varying
);

CREATE TABLE user_data (
    user_id character varying NOT NULL,
    key character varying NOT NULL,
    data jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE users (
    id character varying NOT NULL,
    nft_count integer NOT NULL,
    name character varying,
    avatar character varying,
    email character varying,
    x_username character varying,
    github_username character varying,
    telegram_username character varying,
    telegram_id character varying,
    wechat_id character varying,
    timezone character varying,
    language character varying,
    extra jsonb,
    evm_wallet_address character varying,
    solana_wallet_address character varying,
    server_wallet_address character varying,
    linked_accounts jsonb,
    current_team_id character varying,
    synced_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    slack_id character varying,
    lark_id character varying
);

CREATE TABLE x402_orders (
    id character varying NOT NULL,
    agent_id character varying NOT NULL,
    chat_id character varying NOT NULL,
    user_id character varying,
    task_id character varying,
    tool_name character varying NOT NULL,
    method character varying NOT NULL,
    url character varying NOT NULL,
    max_value bigint,
    amount bigint NOT NULL,
    asset character varying NOT NULL,
    network character varying NOT NULL,
    pay_to character varying NOT NULL,
    payer character varying,
    tx_hash character varying,
    status character varying NOT NULL,
    error character varying,
    http_status integer,
    description character varying,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY agent_activities
    ADD CONSTRAINT agent_activities_pkey PRIMARY KEY (id);

ALTER TABLE ONLY agent_data
    ADD CONSTRAINT agent_data_pkey PRIMARY KEY (id);

ALTER TABLE ONLY agent_posts
    ADD CONSTRAINT agent_posts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY agent_quotas
    ADD CONSTRAINT agent_quotas_pkey PRIMARY KEY (id);

ALTER TABLE ONLY agent_tool_data
    ADD CONSTRAINT agent_tool_data_pkey PRIMARY KEY (agent_id, tool, key);

ALTER TABLE ONLY agents
    ADD CONSTRAINT agents_pkey PRIMARY KEY (id);

ALTER TABLE ONLY app_settings
    ADD CONSTRAINT app_settings_pkey PRIMARY KEY (key);

ALTER TABLE ONLY autonomous_executions
    ADD CONSTRAINT autonomous_executions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY autonomous_tasks
    ADD CONSTRAINT autonomous_tasks_pkey PRIMARY KEY (id);

ALTER TABLE ONLY chat_messages
    ADD CONSTRAINT chat_messages_pkey PRIMARY KEY (id);

ALTER TABLE ONLY chat_tool_data
    ADD CONSTRAINT chat_tool_data_pkey PRIMARY KEY (chat_id, tool, key);

ALTER TABLE ONLY chats
    ADD CONSTRAINT chats_pkey PRIMARY KEY (id);

ALTER TABLE ONLY credit_accounts
    ADD CONSTRAINT credit_accounts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY credit_events
    ADD CONSTRAINT credit_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY credit_transactions
    ADD CONSTRAINT credit_transactions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY memory_entries
    ADD CONSTRAINT memory_entries_pkey PRIMARY KEY (id);

ALTER TABLE ONLY memory_summaries
    ADD CONSTRAINT memory_summaries_pkey PRIMARY KEY (id);

ALTER TABLE ONLY share_links
    ADD CONSTRAINT share_links_pkey PRIMARY KEY (id);

ALTER TABLE ONLY team_activity_feed
    ADD CONSTRAINT team_activity_feed_pkey PRIMARY KEY (team_id, activity_id);

ALTER TABLE ONLY team_channel_chats
    ADD CONSTRAINT team_channel_chats_pkey PRIMARY KEY (channel_type, chat_id);

ALTER TABLE ONLY team_channel_data
    ADD CONSTRAINT team_channel_data_pkey PRIMARY KEY (team_id, channel_type);

ALTER TABLE ONLY team_channels
    ADD CONSTRAINT team_channels_pkey PRIMARY KEY (team_id, channel_type);

ALTER TABLE ONLY team_invites
    ADD CONSTRAINT team_invites_code_key UNIQUE (code);

ALTER TABLE ONLY team_invites
    ADD CONSTRAINT team_invites_pkey PRIMARY KEY (id);

ALTER TABLE ONLY team_links
    ADD CONSTRAINT team_links_pkey PRIMARY KEY (id);

ALTER TABLE ONLY team_members
    ADD CONSTRAINT team_members_pkey PRIMARY KEY (team_id, user_id);

ALTER TABLE ONLY team_post_feed
    ADD CONSTRAINT team_post_feed_pkey PRIMARY KEY (team_id, post_id);

ALTER TABLE ONLY team_skills
    ADD CONSTRAINT team_skills_pkey PRIMARY KEY (id);

ALTER TABLE ONLY team_subscriptions
    ADD CONSTRAINT team_subscriptions_pkey PRIMARY KEY (team_id, agent_id);

ALTER TABLE ONLY team_wallets
    ADD CONSTRAINT team_wallets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY teams
    ADD CONSTRAINT teams_pkey PRIMARY KEY (id);

ALTER TABLE ONLY templates
    ADD CONSTRAINT templates_pkey PRIMARY KEY (id);

ALTER TABLE ONLY user_data
    ADD CONSTRAINT user_data_pkey PRIMARY KEY (user_id, key);

ALTER TABLE ONLY users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

ALTER TABLE ONLY x402_orders
    ADD CONSTRAINT x402_orders_pkey PRIMARY KEY (id);

CREATE INDEX ix_agent_activities_agent_id ON agent_activities USING btree (agent_id);

CREATE INDEX ix_agent_activities_post_id ON agent_activities USING btree (post_id);

CREATE INDEX ix_agent_posts_agent_id ON agent_posts USING btree (agent_id);

CREATE UNIQUE INDEX ix_agents_slug ON agents USING btree (slug);

CREATE INDEX ix_agents_upstream_id ON agents USING btree (upstream_id);

CREATE INDEX ix_agents_visibility ON agents USING btree (visibility);

CREATE INDEX ix_autonomous_executions_task_id_id ON autonomous_executions USING btree (task_id, id);

CREATE INDEX ix_autonomous_tasks_enabled ON autonomous_tasks USING btree (enabled);

CREATE INDEX ix_autonomous_tasks_team_id ON autonomous_tasks USING btree (team_id);

CREATE INDEX ix_chat_messages_agent_id_author_type ON chat_messages USING btree (agent_id, author_type);

CREATE INDEX ix_chat_messages_agent_id_chat_id ON chat_messages USING btree (agent_id, chat_id);

CREATE INDEX ix_chat_messages_chat_id ON chat_messages USING btree (chat_id);

CREATE INDEX ix_chats_agent_user ON chats USING btree (agent_id, user_id);

CREATE INDEX ix_credit_accounts_owner ON credit_accounts USING btree (owner_type, owner_id);

CREATE INDEX ix_credit_events_account_id ON credit_events USING btree (account_id);

CREATE INDEX ix_credit_events_agent_id ON credit_events USING btree (agent_id);

CREATE INDEX ix_credit_events_created_at ON credit_events USING btree (created_at);

CREATE INDEX ix_credit_events_fee_dev ON credit_events USING btree (fee_dev_account);

CREATE UNIQUE INDEX ix_credit_events_upstream ON credit_events USING btree (upstream_type, upstream_tx_id);

CREATE INDEX ix_credit_events_user_id ON credit_events USING btree (user_id);

CREATE INDEX ix_credit_transactions_account ON credit_transactions USING btree (account_id);

CREATE INDEX ix_credit_transactions_event_id ON credit_transactions USING btree (event_id);

CREATE INDEX ix_memory_entries_topic ON memory_entries USING btree (agent_id, scope, scope_key, topic, status, created_at);

CREATE INDEX ix_memory_summaries_scope_key ON memory_summaries USING btree (scope, scope_key);

CREATE UNIQUE INDEX ix_memory_summaries_topic ON memory_summaries USING btree (agent_id, scope, scope_key, topic);

CREATE INDEX ix_share_links_expires_at ON share_links USING btree (expires_at);

CREATE INDEX ix_share_links_target ON share_links USING btree (target_type, target_id, agent_id, expires_at);

CREATE INDEX ix_team_activity_feed_team_created ON team_activity_feed USING btree (team_id, created_at);

CREATE INDEX ix_team_channel_chats_team ON team_channel_chats USING btree (team_id, channel_type);

CREATE UNIQUE INDEX ix_team_channels_lark_tenant ON team_channels USING btree (((config ->> 'tenant_key'::text))) WHERE ((channel_type)::text = 'lark'::text);

CREATE UNIQUE INDEX ix_team_channels_slack_workspace ON team_channels USING btree (((config ->> 'workspace_id'::text))) WHERE ((channel_type)::text = 'slack'::text);

CREATE INDEX ix_team_invites_team_id ON team_invites USING btree (team_id);

CREATE UNIQUE INDEX ix_team_links_connected_account ON team_links USING btree (connected_account_id);

CREATE INDEX ix_team_links_team ON team_links USING btree (team_id);

CREATE INDEX ix_team_members_user_team ON team_members USING btree (user_id, team_id);

CREATE INDEX ix_team_post_feed_team_created ON team_post_feed USING btree (team_id, created_at);

CREATE UNIQUE INDEX ix_team_skills_team_name ON team_skills USING btree (team_id, name);

CREATE INDEX ix_team_subscriptions_agent_id ON team_subscriptions USING btree (agent_id);

CREATE INDEX ix_team_wallets_team ON team_wallets USING btree (team_id);

CREATE UNIQUE INDEX ix_team_wallets_team_name ON team_wallets USING btree (team_id, name);

CREATE INDEX ix_teams_created_by ON teams USING btree (created_by);

CREATE INDEX ix_users_lark_id ON users USING btree (lark_id);

CREATE INDEX ix_users_slack_id ON users USING btree (slack_id);

CREATE INDEX ix_users_telegram_id ON users USING btree (telegram_id);

CREATE INDEX ix_users_telegram_username ON users USING btree (telegram_username);

CREATE INDEX ix_users_wechat_id ON users USING btree (wechat_id);

CREATE INDEX ix_users_x_username ON users USING btree (x_username);

CREATE INDEX ix_x402_orders_agent_id ON x402_orders USING btree (agent_id);

CREATE INDEX ix_x402_orders_chat_id ON x402_orders USING btree (chat_id);

CREATE INDEX ix_x402_orders_created_at ON x402_orders USING btree (created_at);

CREATE INDEX ix_x402_orders_status ON x402_orders USING btree (status);

CREATE UNIQUE INDEX uq_autonomous_executions_task_running ON autonomous_executions USING btree (task_id) WHERE ((status)::text = 'running'::text);
