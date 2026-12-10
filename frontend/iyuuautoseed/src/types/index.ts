export interface HostToast {
  success: (message: string) => void
  info: (message: string) => void
  warning: (message: string) => void
  error: (message: string) => void
}

export interface RunCounts {
  scanned?: number
  eligible?: number
  total: number
  realtotal: number
  success: number
  exist: number
  fail: number
  cached: number
  dead: number
  skipped: number
}

export interface LiveRunState {
  running: boolean
  phase: string
  phase_label: string
  trigger: string
  run_id: string
  started_at: string
  current_downloader: string
  target_downloader: string
  scanned_torrents: number
  eligible_torrents: number
  processed_batches: number
  total_batches: number
  message: string
  counts: RunCounts
}

export interface DownloaderCard {
  name: string
  type: string
  active: boolean
  is_source: boolean
  is_target: boolean
  is_split_target: boolean
  recheck_pending: number
  last_scanned: number
  last_eligible: number
  last_success: number
  last_exist: number
  last_fail: number
  recent_injected: number
  recent_failed: number
}

export interface CacheCounts {
  success: number
  retry: number
  dead: number
  temp_error: number
  total: number
}

export interface SiteSummary {
  total: number
  enabled: number
  ok: number
  warning: number
}

export interface SeedPolicy {
  skipverify: boolean
  auto_start: boolean
  auto_category: boolean
  reuse_save_path: boolean
  addhosttotag: boolean
  labelsafterseed: string
  categoryafterseed: string
  size_gb: number
}

export type RecordStatus =
  | 'success'
  | 'fail_retry'
  | 'fail_dead'
  | 'fail_temp'
  | 'fail_downloader'
  | 'fail_credential'

export interface SeedRecord {
  id: string
  run_id: string
  timestamp: string
  status: RecordStatus
  torrent_name: string
  source_hash: string
  target_hash: string
  actual_hash: string
  repacked?: boolean
  site_name: string
  site_domain: string
  site_id?: number | string | null
  torrent_id?: number | string | null
  details_url: string
  source_downloader: string
  target_downloader: string
  downloader_type: string
  save_path: string
  category: string
  tags: string[]
  size_bytes: number
  skip_verify: boolean
  auto_start: boolean
  recheck_state: string
  recheck_updated_at?: string
  error_stage: string
  error_code?: number | null
  error_brief: string
  error_reason: string
  error_detail: string
  masked_url: string
  retry_tries: number
  retry_max: number
}

export interface RunDownloaderStat {
  name: string
  type: string
  target_downloader: string
  scanned: number
  eligible: number
  success: number
  exist: number
  fail: number
  skipped: number
}

export interface RunHistoryItem {
  run_id: string
  round_seq: number
  trigger: string
  status: 'completed' | 'aborted' | 'stopped' | 'error'
  started_at: string
  finished_at: string
  duration_sec: number
  abort_reason: string
  abort_message: string
  iyuu_soft_fails: number
  counts: RunCounts
  downloaders: RunDownloaderStat[]
  skip_reasons: Record<string, number>
  site_fail_counts: Record<string, number>
  failure_reasons: { reason: string; site: string }[]
  precheck_down: string[]
  credential_sites: string[]
  hold_notices: string[]
}

export interface StatusPayload {
  enabled: boolean
  configured: boolean
  has_token: boolean
  cron: string
  next_run_time: string
  round_seq: number
  split_mode: boolean
  auto_downloader: string
  policy: SeedPolicy
  running: boolean
  recheck_running: boolean
  recheck_pending: number
  live: LiveRunState
  latest_run: RunHistoryItem | null
  recent_summary: {
    total: number
    success: number
    fail: number
  }
  recent_records: SeedRecord[]
  downloaders: DownloaderCard[]
  cache_counts: CacheCounts
  site_summary: SiteSummary
}

export interface RecordsResponse {
  items: SeedRecord[]
  total: number
  page: number
  page_size: number
  counts: {
    all: number
    success: number
    failed: number
    fail_retry: number
    fail_dead: number
    fail_temp: number
  }
  filters: {
    downloaders: string[]
    sites: string[]
  }
}

export interface SiteDiagItem {
  id: number | string | null
  name: string
  domain: string
  url: string
  custom: boolean
  enabled_for_seed: boolean
  iyuu_matched: boolean | null
  iyuu_sid: number | string | null
  health: 'ok' | 'down' | 'credential' | 'rate_limited' | 'held' | 'unknown'
  health_label: string
  probe_note: string
  round_requests: number
  round_limit: number
  fail_streak: number
  fail_rounds: number
  hold_remaining_rounds: number
  cooldown_remaining_sec: number
  total_success: number
  total_fail: number
  last_success_at: string
  last_fail_at: string
  last_error: string
}

export interface RecheckItem {
  downloader: string
  downloader_type: string
  downloader_active: boolean
  hash: string
  name: string
  site_name: string
  save_path: string
  size_bytes: number
  state: string
  progress: number
  can_seeding: boolean
  is_seeding: boolean
  auto_rechecked: boolean
}

export interface CacheRow {
  hash: string
  bucket: 'retry' | 'dead' | 'temp_error' | 'success'
  tries: number
  max: number
  last_at: string
  next_retry_at: string
  torrent_name: string
  site_name: string
  target_downloader: string
  error_brief: string
  error_reason: string
  details_url: string
}

export interface CachesResponse {
  counts: CacheCounts
  items: CacheRow[]
  total: number
  page: number
  page_size: number
}

export interface DownloaderOption {
  title: string
  value: string
  type: string
  active: boolean
}

export interface SiteOption {
  title: string
  value: number | string
  domain: string
  custom: boolean
}

export interface OptionsPayload {
  downloaders: DownloaderOption[]
  sites: SiteOption[]
}
