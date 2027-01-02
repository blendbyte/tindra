export interface UserPermissions {
  manage_projects: boolean
  manage_users: boolean
  manage_alerts: boolean
  manage_issues: boolean
}

/** End-user of the instrumented app, from sentry_sdk.set_user(). */
export interface AppUser {
  identity: string
  user_id: string | null
  username: string | null
  email: string | null
  name: string | null
  last_seen: string
  project_id: string
}

/** `all` sees every project; `teams` only sees the projects of their teams. */
export type ProjectAccessMode = 'all' | 'teams'

export interface User {
  id: string
  email: string
  name: string
  has_password: boolean
  mfa_enabled: boolean
  weekly_digest: boolean
  timezone: string
  permissions: UserPermissions
  project_access: ProjectAccessMode
  created_at: string
}

export interface ScrubPattern {
  name: string
  pattern: string
  builtin: boolean
  enabled: boolean
}

export interface Project {
  id: string
  slug: string
  name: string
  public_key: string
  passthrough_dsn: string | null
  scrub_fields: string[]
  profiling_enabled: boolean
  scrub_patterns: ScrubPattern[]
  created_at: string
  event_count: number
  events_24h: number
  storage_bytes: number
  log_count: number
  tx_count: number
}

export type ProjectMetadata = Pick<Project, 'id' | 'slug' | 'name' | 'public_key'>

export interface ProjectQuota {
  events_this_month: number
  /** Monthly event limit (errors + transactions). 0 = unlimited. */
  event_limit: number
  /** Configured envelope rate limit per minute. 0 = disabled. */
  rate_limit_per_min: number
  /** Events consumed in the current 1-minute window. */
  rate_limit_used: number
  /** ISO-8601 timestamp when the current window resets. Absent when no active window. */
  rate_limit_reset_at: string | null
  /** Per-day event counts for the last 30 days, oldest-first. */
  daily_volume: number[]
}

export interface ServerSettings {
  project_limit: number
  /** Monthly per-project event limit (errors + transactions). 0 = unlimited. */
  event_limit: number
  user_limit: number
  /** Instance-wide row cap for stored logs. 0 = no cap. */
  log_row_limit: number
  /** Instance-wide row cap for stored transactions. 0 = no cap. */
  tx_row_limit: number
  version: string
  commit: string
  billing_url?: string
  latest_version?: string
  update_available: boolean
  release_url?: string
}

/** Returned by GET /api/stats - for the managed hosting control plane. */
export interface InstanceHealth {
  db_size_bytes: number
  events_total: number
  tx_total: number
  logs_total: number
  events_24h: number
  tx_24h: number
  logs_24h: number
  oldest_event_at: string | null
  oldest_tx_at: string | null
  oldest_log_at: string | null
  retention_days: number
  events_size_bytes: number
  tx_size_bytes: number
  logs_size_bytes: number
}

export type IssueStatus = 'open' | 'resolved' | 'ignored' | 'regressed'
export type IssueLevel = 'fatal' | 'error' | 'warning' | 'info'

export interface DashboardIssuePage {
  issues: Pick<Issue, 'id' | 'short_id' | 'project_id' | 'title' | 'level' | 'event_count' | 'sparkline'>[]
  total: number
}

export interface IssueListPage {
  issues: Issue[]
  total: number
  has_more: boolean
  next_cursor_time?: string
  next_cursor_id?: string
  next_cursor_rank?: number
}

export type IssueKind = 'error' | 'n1_query'

export interface Issue {
  id: string
  project_id: string
  /** Project prefix and issue number, such as BACKEND-42. */
  short_id: string
  fingerprint: string
  title: string
  level: IssueLevel
  kind: IssueKind
  status: IssueStatus
  event_count: number
  user_count: number
  first_seen: string
  last_seen: string
  environment: string | null
  release: string | null
  release_id: string | null
  first_release?: string | null
  regressed_at?: string | null
  assignee_id: string | null
  assignee_email: string | null
  sparkline?: number[]
  ignore_until?: string | null
  ignore_count_limit?: number | null
  ignore_count?: number
}

export interface PerfEvent {
  id: string
  issue_id: string
  transaction_id: string
  transaction: string
  span_count: number
  total_ms: number
  created_at: string
}

export interface Event {
  id: string
  project_id: string
  issue_id: string
  timestamp: string
  received_at: string
  level: string | null
  environment: string | null
  release: string | null
  platform: string | null
  trace_id?: string | null
  payload: Record<string, unknown>
}

export interface Transaction {
  id: string
  project_id: string
  trace_id: string
  transaction: string
  op: string
  status: string
  duration_ms: number
  start_timestamp: string
  environment: string | null
  measurements?: Record<string, { value?: number } | number> | null
}

export interface TransactionListPage {
  transactions: Transaction[]
  next_cursor_time?: string
  next_cursor_id?: string
}

export interface TransactionSummary {
  transaction: string
  op: string
  project_id: string
  sample_count: number
  tpm: number
  p50: number
  p95: number
  apdex: number
  failure_rate: number
  time_spent_ms: number
}

export interface Span {
  id: string
  transaction_id: string
  span_id: string
  parent_span_id: string
  op: string
  description: string
  status: string
  start_offset_ms: number
  duration_ms: number
  is_critical: boolean
  start_timestamp_ms: number
  data?: Record<string, unknown>
}

export interface TraceError {
  event_id: string
  span_id: string
  timestamp: string
  issue_id: string
  short_id: string
  title: string
  level: string
  status: string
}

export interface ApiToken {
  id: string
  /** Empty for a provisioning token, which belongs to no project. */
  project_id: string
  name: string
  writable: boolean
  /** True for a provisioning token: it can create projects, but not change them or read events. */
  create_projects: boolean
  created_at: string
  last_used_at: string | null
  /** Null for a token that never expires. */
  expires_at: string | null
}

export interface Release {
  id: string
  project_id: string
  version: string
  deployed_at: string
  new_issues: number
  regressed_issues: number
  tx_count: number
  tx_p50: number
  tx_error_rate: number
  created_at: string
}

export interface ReleaseIssue {
  id: string
  short_id: string
  title: string
  status: string
  level: string
  first_seen: string
  last_seen: string
  event_count: number
  category: 'new' | 'regressed' | 'ongoing'
}

export type ReleaseMetadata = Pick<Release, 'id' | 'project_id' | 'version' | 'deployed_at' | 'created_at'>

export interface ReleaseHealthPage {
  releases: (ReleaseMetadata & Pick<Release, 'new_issues' | 'regressed_issues'>)[]
}

export interface ReleaseListPage {
  releases: Release[]
  total: number
  has_more: boolean
  next_cursor_time?: string
  next_cursor_id?: string
}

export interface ReleaseTxSummary {
  transaction: string
  op: string
  sample_count: number
  p50: number
  p95: number
  error_rate: number
}

export interface Comment {
  id: string
  issue_id: string
  user_id: string
  user_email: string
  user_name: string
  body: string
  created_at: string
  updated_at: string
}

/** A named set of users that projects can be attached to. */
export interface Team {
  id: string
  name: string
  member_ids: string[]
  created_at: string
}

/** The teams a project belongs to. Their members see it, and so does everyone with access to all projects. */
export interface ProjectTeams {
  team_ids: string[]
}

/**
 * What a change of access does to alert rules, answered by the endpoints that take
 * `?dry_run=true`: who stops being notified by which rule, and which push rules are
 * paused because nobody is left to notify.
 */
export interface AlertImpact {
  removed_recipients: { user_id: string; user_name: string; rule_id: string; rule_name: string }[]
  paused_rules: { id: string; name: string }[]
}

export interface ProjectTeamEntry extends ProjectTeams {
  project_id: string
}

/** What the people pickers get: just enough to choose someone. */
export interface Person {
  id: string
  name: string
  email: string
}

export interface Invite {
  id: string
  email: string
  name?: string
  inviter_id?: string
  project_access: ProjectAccessMode
  /** The teams the person joins when they accept. */
  team_ids: string[]
  expires_at: string
  accepted_at?: string
}

export type AlertTrigger =
  | 'new_issue'
  | 'regressed'
  | 'new_or_regressed'
  | 'event_count'
  | 'log_count'
  | 'cron_missed'
  | 'cron_error'
  | 'uptime_down'
  | 'uptime_recovered'

export type CronMonitorState = 'unknown' | 'ok' | 'missed' | 'error' | 'in_progress'
export type CronMonitorStatus = 'active' | 'paused'

export interface CheckinDot {
  status: 'ok' | 'error' | 'in_progress'
  received_at: string
}

export interface CronMonitor {
  id: string
  project_id: string
  name: string
  /** Unique per project; SDKs can send it as monitor_slug. */
  slug: string
  schedule: string
  grace_period_secs: number
  status: CronMonitorStatus
  is_running: boolean
  last_ok_at: string | null
  next_expected_at: string | null
  last_checkin_status: string | null
  last_checkin_at: string | null
  created_at: string
  state: CronMonitorState
  recent_checkins: CheckinDot[]
}

export interface CronCheckin {
  id: string
  monitor_id: string
  status: 'in_progress' | 'ok' | 'error'
  duration_ms: number | null
  environment: string | null
  started_at: string | null
  finished_at: string | null
  received_at: string
}
export type AlertChannel = 'webhook' | 'slack' | 'discord' | 'teams' | 'email' | 'push'

export interface AlertRule {
  id: string
  project_ids: string[]
  /** True when saved without projects. A non-global rule whose projects were all deleted never fires. */
  is_global?: boolean
  name: string
  enabled: boolean
  trigger: AlertTrigger
  threshold: number | null
  window_mins: number | null
  channel: AlertChannel
  webhook_url: string | null
  email_to: string | null
  /** Users a push rule notifies on all their registered devices. */
  recipient_ids?: string[]
  cooldown_mins: number
  filter_level: string | null
  /** Environments the rule matches; empty matches all of them. */
  filter_environments: string[]
  min_occurrences: number | null
  filter_search?: string | null
  last_fired_at: string | null
  created_at: string
}

export type UptimeMonitorState = 'unknown' | 'up' | 'down'
export type UptimeMonitorStatus = 'active' | 'paused'

export interface UptimeCheckDot {
  status: 'up' | 'down'
  checked_at: string
}

export interface UptimeMonitor {
  id: string
  project_id: string
  name: string
  url: string
  method: 'GET' | 'HEAD'
  interval_secs: number
  timeout_secs: number
  expected_codes: string
  body_contains: string | null
  status: UptimeMonitorStatus
  state: UptimeMonitorState
  consecutive_failures: number
  last_checked_at: string | null
  last_ok_at: string | null
  next_check_at: string | null
  last_status_code: number | null
  last_response_ms: number | null
  last_error: string | null
  went_down_at: string | null
  recovered_at: string | null
  created_at: string
  recent_checks: UptimeCheckDot[]
}

export interface UptimeCheck {
  id: string
  monitor_id: string
  status: 'up' | 'down'
  status_code: number | null
  response_ms: number | null
  error: string | null
  checked_at: string
}

export interface UptimeStats {
  uptime_pct_24h: number
  uptime_pct_7d: number
  uptime_pct_30d: number
  avg_response_ms_24h: number | null
}

export type AlertFiringStatus = 'pending' | 'success' | 'failed'

export interface AlertFiring {
  id: string
  rule_id: string
  fired_at: string
  trigger: string
  channel: AlertChannel
  status: AlertFiringStatus
  status_code?: number
  error?: string
  item_count?: number
  attempt: number
  next_retry_at?: string
}

export interface Log {
  id: string
  project_id: string
  timestamp: string
  received_at: string
  level: string
  body: string
  trace_id?: string | null
  span_id?: string | null
  environment?: string | null
  release?: string | null
  attributes: Record<string, unknown>
  /** Transaction sharing this log's trace_id, when one exists. */
  transaction_id?: string | null
}

export interface LogListPage {
  logs: Log[]
  has_more: boolean
  next_cursor_time?: string
  next_cursor_id?: string
}

export interface HistogramBucket {
  time: string
  count: number
}

export interface EventSummary {
  id: string
  timestamp: string
  received_at: string
  level: string | null
  environment: string | null
  release: string | null
  tags: Record<string, string>
}

export interface EventListPage {
  events: EventSummary[]
  has_more: boolean
  next_cursor_time?: string
  next_cursor_id?: string
}

export interface IssueHistoryEntry {
  id: string
  issue_id: string
  actor_id: string | null
  event_type: 'created' | 'regressed' | 'status_changed' | 'assigned' | string
  details: Record<string, unknown>
  created_at: string
}

export interface TagValue {
  value: string
  count: number
  pct: number
}

export interface TagSummary {
  key: string
  total: number
  values: TagValue[]
}

export interface TxBucket {
  time: string
  count: number
  p50: number
  p95: number
}

export interface TxCountTimeseries {
  buckets: Pick<TxBucket, 'time' | 'count'>[]
  bucket_size: '5min' | 'hour' | 'day'
}

export interface TxTimeseries {
  buckets: TxBucket[]
  bucket_size: '5min' | 'hour' | 'day'
}

export interface TxListPage {
  transactions: Transaction[]
  next_cursor_time?: string
  next_cursor_id?: string
}

export interface AuditRow {
  id: string
  event_type: string
  actor_id: string | null
  actor_email: string | null
  actor_token_id: string | null
  actor_token_name: string | null
  project_id: string | null
  target_id: string | null
  ip: string
  details: Record<string, unknown>
  created_at: string
}

export interface SpanSummary {
  op: string
  description: string
  sample_count: number
  rate: number
  p50: number
  p95: number
  total_ms: number
  connection: boolean
  time_pct: number | null
  error_rate: number
  miss_rate?: number | null
}

export interface SpanBucket {
  time: string
  count: number
}

export interface SpanTimeseries {
  buckets: SpanBucket[]
  bucket_size: '5min' | 'hour' | 'day'
}

export interface SpanSample {
  span_id: string
  transaction_id: string
  op: string
  description: string
  duration_ms: number
  status: string
  start_timestamp: string
  transaction_name: string
  trace_id: string
}

export interface VitalStat {
  p75: number
  pass_rate: number
  count: number
}

export interface WebVitalsSummary {
  lcp: VitalStat
  fcp: VitalStat
  cls: VitalStat
  inp: VitalStat
  ttfb: VitalStat
}

export interface WebVitalsPage {
  transaction: string
  sessions: number
  lcp_p75: number
  inp_p75: number
  cls_p75: number
  pass_rate: number
}

export interface FlameNode {
  function: string
  module?: string
  filename?: string
  lineno?: number
  in_app?: boolean
  self_samples: number
  total_samples: number
  children?: FlameNode[]
}

export interface FlameGraph {
  sample_count: number
  idle_samples: number
  /** Measured at fold time, so 0 means it could not be determined. */
  sample_interval_ns: number
  duration_ns: number
  thread_id?: string
  thread_name?: string
  root: FlameNode
}

export interface PushConfig {
  enabled: boolean
  public_key: string
}

/** A browser or installed app registered for Web Push. */
export interface PushSubscriptionInfo {
  id: string
  endpoint: string
  label: string
  failure_count: number
  last_success_at: string | null
  created_at: string
}
