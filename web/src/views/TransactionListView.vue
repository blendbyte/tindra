<script setup lang="ts">
import { ref, computed, watch, onUnmounted } from 'vue'
import { useRouter, useRoute } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import { useProjectsStore } from '@/stores/projects'
import { usePerformanceStore } from '@/stores/performance'
import { apiFetch } from '@/api/client'
import { useToast } from '@/composables/useToast'
import { investigationQuery } from '@/router/investigation'
import { useInvestigationStore } from '@/stores/investigation'
import type { Transaction, TransactionSummary, TxTimeseries, ReleaseMetadata, TransactionListPage } from '@/api/types'
import { formatDuration, formatRate, formatFraction } from '@/utils/formatters'
import { spanStatusLabel } from '@/utils/spanStatus'
import { useFormatters } from '@/composables/useFormatters'
import FilterChip from '@/components/FilterChip.vue'
import Icon from '@/components/Icon.vue'
import BrandMark from '@/components/BrandMark.vue'
import TimeseriesChart from '@/components/TimeseriesChart.vue'
import PerformanceSubnav from '@/components/PerformanceSubnav.vue'
import { failureClass, perfChanges, perfVerdict, MIN_SAMPLES } from './performance/changes'
import { useAppUserStore, routeUserIdentity } from '@/stores/appUser'
import { useProjectAccess, NO_ACCESS_TITLE, NO_ACCESS_BODY } from '@/composables/useProjectAccess'

const router = useRouter()
const route = useRoute()
const projects = useProjectsStore()
const investigation = useInvestigationStore()
const perf = usePerformanceStore()
const appUser = useAppUserStore()
const { formatRel } = useFormatters()
const lensIdentity = computed(() => routeUserIdentity(route.query) || appUser.identity)
const userMode = computed(() => !!lensIdentity.value)

const effectiveProjectIds = computed(() => projects.selectedIds)

const WINDOW_MAP: Record<string, number> = { '1h': 1, '24h': 24, '7d': 168, '30d': 720, '90d': 2160 }
function lsGet(key: string): string | null {
  try { return localStorage.getItem('tindra:transactions:' + key) } catch { return null }
}
function lsSet(key: string, val: string | null) {
  try {
    if (val === null) localStorage.removeItem('tindra:transactions:' + key)
    else localStorage.setItem('tindra:transactions:' + key, val)
  } catch {}
}

const opFilter = ref((() => {
  const v = route.query['op']
  if (typeof v === 'string' && v) return v
  return lsGet('op') ?? 'All'
})())

const releaseFilter = ref((() => {
  const v = route.query['release']
  return typeof v === 'string' ? v : 'All'
})())

const hours = computed(() => WINDOW_MAP[perf.windowHrs] ?? 24)

type SortCol = 'transaction' | 'sample_count' | 'tpm' | 'p50' | 'p95' | 'apdex' | 'failure_rate' | 'time_spent_ms'
const VALID_SORT_COLS: SortCol[] = ['transaction', 'sample_count', 'tpm', 'p50', 'p95', 'apdex', 'failure_rate', 'time_spent_ms']
const rawSort = (() => { const v = route.query['sort']; return typeof v === 'string' ? v : (lsGet('sort') ?? 'time_spent_ms') })()
const sortCol = ref<SortCol>(VALID_SORT_COLS.includes(rawSort as SortCol) ? rawSort as SortCol : 'time_spent_ms')
const sortDir = ref<'asc' | 'desc'>((() => { const v = route.query['dir']; return (typeof v === 'string' ? v : (lsGet('dir') ?? 'desc')) === 'asc' ? 'asc' : 'desc' })())

function toggleSort(col: SortCol) {
  if (sortCol.value === col) {
    sortDir.value = sortDir.value === 'desc' ? 'asc' : 'desc'
  } else {
    sortCol.value = col
    sortDir.value = col === 'transaction' ? 'asc' : 'desc'
  }
}

// Sync filters → URL (restores view on F5)
watch([opFilter, releaseFilter, sortCol, sortDir, lensIdentity], () => {
  const query = { ...route.query }
  for (const key of ['op', 'release', 'sort', 'dir', 'user']) delete query[key]
  if (opFilter.value !== 'All' && !userMode.value) query.op = opFilter.value
  if (releaseFilter.value !== 'All' && !userMode.value) query.release = releaseFilter.value
  if (lensIdentity.value) query.user = lensIdentity.value
  if (sortCol.value !== 'time_spent_ms' || sortDir.value !== 'desc') {
    query.sort = sortCol.value
    query.dir = sortDir.value
  }
  const pid = route.query.project_id
  router.replace({ query: { ...query, ...(pid ? { project_id: pid as string } : {}) } })
})

// Persist op/sort/dir to localStorage (window+env handled by the store)
watch([opFilter, sortCol, sortDir], () => {
  lsSet('op', opFilter.value !== 'All' ? opFilter.value : null)
  lsSet('sort', sortCol.value !== 'time_spent_ms' ? sortCol.value : null)
  lsSet('dir', sortDir.value !== 'desc' ? sortDir.value : null)
})

// Fetch available releases for the release filter chip
const { data: releasesPage } = useQuery({
  queryKey: ['releases', 'metadata'],
  queryFn: ({ signal }) => apiFetch<{ releases: ReleaseMetadata[] }>('/api/releases/metadata', { signal }),
})

const releaseOptions = computed(() => {
  const projectSet = effectiveProjectIds.value.length > 0 ? new Set(effectiveProjectIds.value) : null
  const versions = (releasesPage.value?.releases ?? [])
    .filter((r) => !projectSet || projectSet.has(r.project_id))
    .map((r) => r.version)
  return ['All', ...Array.from(new Set(versions))]
})

// Base params: window + env + project + release - no op filter
const txParams = computed(() => {
  const p = new URLSearchParams()
  p.set('hours', String(hours.value))
  if (perf.envFilter !== 'All') p.set('env', perf.envFilter)
  if (!userMode.value && releaseFilter.value !== 'All') p.set('release', releaseFilter.value)
  if (lensIdentity.value) p.set('user', lensIdentity.value)
  for (const id of effectiveProjectIds.value) p.append('project_id', id)
  return p.toString()
})

const traceParams = computed(() => {
  const p = new URLSearchParams()
  p.set('hours', String(hours.value))
  p.set('user', lensIdentity.value)
  p.set('limit', '50')
  if (perf.envFilter !== 'All') p.set('environment', perf.envFilter)
  for (const id of effectiveProjectIds.value) p.append('project_id', id)
  return p.toString()
})

// Timeseries params include op so the chart tracks the selected op
const txParamsWithOp = computed(() => {
  if (userMode.value || opFilter.value === 'All') return txParams.value
  const p = new URLSearchParams(txParams.value)
  p.set('op', opFilter.value)
  return p.toString()
})

// Always fetch all summaries - op filtering is client-side for instant feedback
const { data: rawSummaries, isLoading: summariesLoading, isError: summariesError, refetch: refetchSummaries } = useQuery({
  queryKey: computed(() => ['transaction-summaries', investigation.scopeKey, txParams.value]),
  queryFn: ({ signal }) => apiFetch<TransactionSummary[]>(investigation.request(`/api/transactions/summaries?${txParams.value}`), { signal }),
  enabled: computed(() => !userMode.value),
})

const { data: tracePage, isLoading: tracesLoading, isError: tracesError, refetch: refetchTraces } = useQuery({
  queryKey: computed(() => ['user-traces', investigation.scopeKey, traceParams.value]),
  queryFn: ({ signal }) => apiFetch<TransactionListPage>(investigation.request(`/api/transactions?${traceParams.value}`), { signal }),
  enabled: computed(() => userMode.value),
})

const { show: showToast } = useToast()
const extraTraces = ref<Transaction[]>([])
const tracesMoreCursor = ref<{ cursor_time: string; cursor_id: string } | null>(null)
const loadingMoreTraces = ref(false)
let paginationVersion = 0
function resetPagination() {
  paginationVersion++
  extraTraces.value = []
  tracesMoreCursor.value = null
  loadingMoreTraces.value = false
}
watch([traceParams, () => investigation.anchor], resetPagination, { flush: 'sync' })
onUnmounted(resetPagination)

watch([releaseFilter, userMode], () => {
  investigation.pageFilterCount = releaseFilter.value !== 'All' && !userMode.value ? 1 : 0
}, { immediate: true })
onUnmounted(() => { investigation.pageFilterCount = 0 })
const traces = computed(() => [...(tracePage.value?.transactions ?? []), ...extraTraces.value])
const tracesHasMore = computed(() => extraTraces.value.length === 0
  ? !!(tracePage.value?.next_cursor_id && tracePage.value?.next_cursor_time)
  : tracesMoreCursor.value != null)
async function loadMoreTraces() {
  const cur = extraTraces.value.length === 0
    ? { cursor_time: tracePage.value?.next_cursor_time, cursor_id: tracePage.value?.next_cursor_id }
    : tracesMoreCursor.value
  if (!cur?.cursor_time || !cur?.cursor_id || loadingMoreTraces.value) return
  investigation.browsingHistory = true
  const version = paginationVersion
  loadingMoreTraces.value = true
  try {
    const p = new URLSearchParams(traceParams.value)
    p.set('cursor_time', cur.cursor_time)
    p.set('cursor_id', cur.cursor_id)
    const page = await apiFetch<TransactionListPage>(investigation.request(`/api/transactions?${p}`))
    if (version !== paginationVersion) return
    extraTraces.value = [...extraTraces.value, ...(page.transactions ?? [])]
    tracesMoreCursor.value = page.next_cursor_id && page.next_cursor_time
      ? { cursor_time: page.next_cursor_time, cursor_id: page.next_cursor_id }
      : null
  } catch {
    if (version === paginationVersion) showToast('Could not load more traces. Try again.', 'error')
  } finally {
    if (version === paginationVersion) loadingMoreTraces.value = false
  }
}
const isLoading = computed(() => userMode.value ? tracesLoading.value : summariesLoading.value)
const isError = computed(() => userMode.value ? tracesError.value : summariesError.value)
function refetch() {
  resetPagination()
  if (userMode.value) refetchTraces()
  else { refetchSummaries(); refetchComparison(); refetchTimeseries() }
}

// Previous period - same window shifted back by one window length, for comparison indicators
const compParams = computed(() => {
  const p = new URLSearchParams(txParams.value)
  p.set('offset', String(hours.value))
  return p.toString()
})

const { data: compSummaries, refetch: refetchComparison } = useQuery({
  queryKey: computed(() => ['transaction-summaries-comp', investigation.scopeKey, compParams.value]),
  queryFn: ({ signal }) => apiFetch<TransactionSummary[]>(investigation.request(`/api/transactions/summaries?${compParams.value}`, true), { signal }),
  enabled: computed(() => !userMode.value && !!rawSummaries.value?.length),
})

const compMap = computed(() => {
  const map = new Map<string, { p50: number; p95: number; sample_count: number }>()
  for (const s of compSummaries.value ?? []) {
    map.set(`${s.transaction}|${s.op}|${s.project_id}`, { p50: s.p50, p95: s.p95, sample_count: s.sample_count })
  }
  return map
})

// The page leads with what changed against the previous window: what fails
// more, then what got slower. It waits for the comparison so it never calls a
// window calm before it has looked.
const changesReady = computed(() => !userMode.value && compSummaries.value !== undefined && filteredSummaries.value.length > 0)
const changes = computed(() => perfChanges(filteredSummaries.value, compSummaries.value ?? []))
const changeVerdict = computed(() => perfVerdict(changes.value, perf.windowHrs))

// A row shows a change only on the same evidence the sentence above it needs,
// so a "↑141%" from six requests never sits under "Nothing got slower".
function getDelta(s: TransactionSummary, metric: 'p50' | 'p95') {
  const prev = compMap.value.get(`${s.transaction}|${s.op}|${s.project_id}`)
  if (!prev || prev[metric] === 0) return null
  if (s.sample_count < MIN_SAMPLES || prev.sample_count < MIN_SAMPLES) return null
  const pct = ((s[metric] - prev[metric]) / prev[metric]) * 100
  if (Math.abs(pct) < 5) return null
  return {
    label: `${pct > 0 ? '↑' : '↓'}${Math.abs(pct).toFixed(0)}%`,
    cls: pct > 0 ? 'tx-delta--worse' : 'tx-delta--better',
  }
}

const { data: timeseries, refetch: refetchTimeseries } = useQuery({
  queryKey: computed(() => ['transaction-timeseries', investigation.scopeKey, txParamsWithOp.value]),
  enabled: computed(() => !userMode.value),
  queryFn: ({ signal }) => apiFetch<TxTimeseries>(investigation.request(`/api/transactions/timeseries?${txParamsWithOp.value}`), { signal }),
})

// Distinct ops and per-op counts, derived live from the full unfiltered dataset
const availableOps = computed(() => {
  const ops = new Set<string>()
  for (const s of rawSummaries.value ?? []) ops.add(s.op)
  return Array.from(ops).sort()
})

const opCounts = computed(() => {
  const counts: Record<string, number> = {}
  for (const s of rawSummaries.value ?? []) counts[s.op] = (counts[s.op] ?? 0) + s.sample_count
  return counts
})

// Client-side filtered list - instant, no extra network request
const filteredSummaries = computed(() => {
  const list = rawSummaries.value ?? []
  return opFilter.value === 'All' ? list : list.filter(s => s.op === opFilter.value)
})

const summaries = computed(() => {
  const list = [...filteredSummaries.value]
  list.sort((a, b) => {
    if (sortCol.value === 'transaction') {
      const cmp = a.transaction.localeCompare(b.transaction)
      return sortDir.value === 'asc' ? cmp : -cmp
    }
    const diff = a[sortCol.value] - b[sortCol.value]
    return sortDir.value === 'desc' ? -diff : diff
  })
  return list
})

function opClass(op: string) {
  return `optag--${op.split('.')[0]}`
}

function formatTimeSpent(ms: number) {
  if (ms >= 3_600_000) return `${(ms / 3_600_000).toFixed(2)}hr`
  if (ms >= 60_000) return `${(ms / 60_000).toFixed(2)}min`
  if (ms >= 1_000) return `${(ms / 1_000).toFixed(2)}s`
  return `${ms}ms`
}

function projectName(projectId: string) {
  return (projects.projects as { id: string; name: string }[])?.find((p) => p.id === projectId)?.name ?? projectId
}

function sortIcon(col: SortCol) {
  if (sortCol.value !== col) return ''
  return sortDir.value === 'desc' ? '↓' : '↑'
}

const noProjects = computed(() => !projects.projects?.length)
const { restricted: restrictedAccess } = useProjectAccess()
const noData = computed(() => !isLoading.value && !isError.value && (userMode.value ? traces.value.length === 0 : filteredSummaries.value.length === 0))

const stats = computed(() => {
  const list = filteredSummaries.value
  if (list.length === 0) return null
  const totalCount = list.reduce((s, x) => s + x.sample_count, 0)
  const totalTpm = list.reduce((s, x) => s + x.tpm, 0)
  const p50 = totalCount > 0 ? list.reduce((s, x) => s + x.p50 * x.sample_count, 0) / totalCount : 0
  const p95 = totalCount > 0 ? list.reduce((s, x) => s + x.p95 * x.sample_count, 0) / totalCount : 0
  const apdex = totalCount > 0 ? list.reduce((s, x) => s + x.apdex * x.sample_count, 0) / totalCount : 0
  const failureRate = totalCount > 0 ? list.reduce((s, x) => s + x.failure_rate * x.sample_count, 0) / totalCount : 0
  return { totalCount, totalTpm, p50, p95, apdex, failureRate }
})

function apdexClass(score: number): string {
  if (score >= 0.94) return 'tx-apdex--good'
  if (score >= 0.70) return 'tx-apdex--fair'
  return 'tx-apdex--poor'
}

</script>

<template>
  <div class="page">
    <PerformanceSubnav>
      <template v-if="projects.projects.length && releaseOptions.length > 1 && !userMode" #actions>
        <FilterChip label="Release" :value="releaseFilter" :options="releaseOptions" @change="releaseFilter = $event" />
      </template>
    </PerformanceSubnav>

    <!-- Empty state: no projects -->
    <div v-if="noProjects" class="empty-state">
      <div class="empty-state__ghosts" aria-hidden="true">
        <div v-for="(w, i) in ['68%','54%','78%','61%','72%']" :key="i" class="ghost-row">
          <span class="ghost ghost--dot" />
          <div style="display:flex;flex-direction:column;gap:6px">
            <span class="ghost ghost--bar" :style="{ width: w }" />
            <span class="ghost ghost--bar" style="width:80px;height:7px;opacity:0.6" />
          </div>
          <span class="ghost ghost--pill" />
          <span class="ghost ghost--bar" style="width:52px;margin-left:auto" />
          <span class="ghost ghost--bar" style="width:48px;margin-left:auto" />
          <span class="ghost ghost--pill" style="width:52px" />
          <span />
        </div>
      </div>
      <div class="empty-state__card">
        <div class="empty-state__icon">
          <BrandMark :size="32" />
        </div>
        <h2 class="empty-state__title">{{ restrictedAccess ? NO_ACCESS_TITLE : 'No projects yet' }}</h2>
        <p v-if="restrictedAccess" class="empty-state__body">{{ NO_ACCESS_BODY }}</p>
        <p v-else class="empty-state__body">
          Create a project to get your DSN, then point your Sentry-compatible SDK at Tindra.
          Transactions appear here automatically once your SDK is connected.
        </p>
        <div v-if="!restrictedAccess" class="empty-state__actions">
          <button class="btn btn--primary" @click="router.push('/settings/projects?new=1')">
            <Icon name="plus" :size="12" />
            Create project
          </button>
        </div>
      </div>
    </div>

    <!-- Normal view -->
    <template v-else>
      <!-- Op tabs - only shown when there are 2+ distinct ops -->
      <div v-if="availableOps.length > 1" class="optabs">
        <button
          class="optab"
          :class="{ 'optab--active': opFilter === 'All' }"
          @click="opFilter = 'All'"
        >
          All
          <span class="optab__count">{{ Object.values(opCounts).reduce((a, b) => a + b, 0).toLocaleString() }}</span>
        </button>
        <button
          v-for="op in availableOps"
          :key="op"
          class="optab"
          :class="{ 'optab--active': opFilter === op }"
          @click="opFilter = op"
        >
          <span class="optab__dot" :class="`optab__dot--${op.split('.')[0]}`" />
          {{ op }}
          <span class="optab__count">{{ (opCounts[op] ?? 0).toLocaleString() }}</span>
        </button>
      </div>

      <!-- What changed: failing more, then slower, against the previous window -->
      <section v-if="changesReady" class="perf-attention" aria-labelledby="perf-verdict">
        <h2 id="perf-verdict" class="perf-verdict">
          <span v-if="changeVerdict.failing" class="perf-verdict__failing">{{ changeVerdict.failing }}</span>{{ changeVerdict.failing && changeVerdict.slower ? ' ' : '' }}<span v-if="changeVerdict.slower" class="perf-verdict__slower">{{ changeVerdict.slower }}</span><template v-if="changeVerdict.clear">{{ changeVerdict.clear }}</template>
        </h2>
        <ul v-if="changes.length" class="perf-changes">
          <li v-for="c in changes" :key="`${c.kind}-${c.summary.transaction}-${c.summary.op}-${c.summary.project_id}`">
            <RouterLink
              class="perf-change"
              :to="{ name: 'transaction-profile', query: { ...investigationQuery(investigation), name: c.summary.transaction, op: c.summary.op, project_id: c.summary.project_id } }"
            >
              <span class="perf-change__chip" :class="`perf-change__chip--${c.kind}`">{{ c.kind === 'failing' ? 'Failing more' : 'Slower' }}</span>
              <span class="perf-change__main">
                <span class="perf-change__name mono">{{ c.summary.transaction }}</span>
                <span class="perf-change__meta">{{ c.summary.op }} · {{ projectName(c.summary.project_id) }} · {{ c.summary.sample_count.toLocaleString() }} requests</span>
              </span>
              <span class="perf-change__delta">
                <template v-if="c.kind === 'failing'">errors {{ formatFraction(c.before) }} <span aria-hidden="true">→</span><span class="sr-only">to</span> <strong>{{ formatFraction(c.after) }}</strong></template>
                <template v-else>p95 {{ formatDuration(c.before) }} <span aria-hidden="true">→</span><span class="sr-only">to</span> <strong>{{ formatDuration(c.after) }}</strong></template>
              </span>
            </RouterLink>
          </li>
        </ul>
      </section>

      <div v-if="stats" class="txstats">
        <div class="txstat">
          <span class="txstat__label">Requests</span>
          <span class="txstat__value">{{ stats.totalCount.toLocaleString() }}</span>
        </div>
        <div class="txstat">
          <span class="txstat__label">TPM</span>
          <span class="txstat__value">{{ formatRate(stats.totalTpm) }}</span>
        </div>
        <div class="txstat">
          <span class="txstat__label">P50</span>
          <span class="txstat__value">{{ formatDuration(stats.p50) }}</span>
        </div>
        <div class="txstat">
          <span class="txstat__label">P95</span>
          <span class="txstat__value">{{ formatDuration(stats.p95) }}</span>
        </div>
        <div class="txstat">
          <span class="txstat__label">Apdex</span>
          <span class="txstat__value" :class="apdexClass(stats.apdex)">{{ stats.apdex.toFixed(2) }}</span>
        </div>
        <div class="txstat">
          <span class="txstat__label">Error rate</span>
          <span class="txstat__value" :class="failureClass(stats.failureRate)">{{ formatFraction(stats.failureRate) }}</span>
        </div>
      </div>

      <!-- Error state -->
      <div v-if="isError" class="txerror">
        <Icon name="alert-circle" :size="16" class="txerror__icon" />
        <span>Couldn't load transactions. Check your connection and try again.</span>
        <button class="btn" @click="refetch()">Retry</button>
      </div>

      <!-- Empty state: no transactions -->
      <div v-else-if="noData" class="empty-state" style="margin-top: 48px">
        <div class="empty-state__card">
          <div class="empty-state__icon empty-state__icon--ok">
            <svg width="28" height="28" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
              <path d="M3 8.5l3 3 7-7" />
            </svg>
          </div>
          <h2 class="empty-state__title">{{ userMode ? `No traces for ${appUser.label || lensIdentity} in this window` : 'No transactions in this window' }}</h2>
          <p class="empty-state__body">{{ userMode ? 'Try a wider window, or check that set_user() runs before the transaction starts.' : 'Try a wider time window or check your SDK configuration.' }}</p>
          <a v-if="projects.projects.length" class="btn" :href="`/projects/${encodeURIComponent((projects.projects.find(p => projects.selectedIds.includes(p.id)) ?? projects.projects[0])!.slug)}/setup?check=transactions`">Check transaction setup</a>
        </div>
      </div>

      <!-- Data view (charts + table) -->
      <template v-else>
        <!-- Charts -->
        <div v-if="timeseries && timeseries.buckets.length > 0" class="txcharts">
          <div class="txchart-panel">
            <div class="txchart-panel__label">Requests</div>
            <TimeseriesChart
              :times="timeseries.buckets.map(b => b.time)"
              :series="[{ id: 'count', label: 'Requests', type: 'bar', values: timeseries.buckets.map(b => b.count) }]"
              :bucket-size="timeseries.bucket_size"
            />
          </div>
          <div class="txchart-panel">
            <div class="txchart-panel__label">
              Latency
              <span class="txchart-panel__legend">
                <span class="txchart-panel__leg"><span class="txchart-panel__leg-dot txchart-panel__leg-dot--p50" />P50</span>
                <span class="txchart-panel__leg"><span class="txchart-panel__leg-dot txchart-panel__leg-dot--p95" />P95</span>
              </span>
            </div>
            <TimeseriesChart
              :times="timeseries.buckets.map(b => b.time)"
              :series="[
                { id: 'p50', label: 'P50', type: 'line', values: timeseries.buckets.map(b => b.p50) },
                { id: 'p95', label: 'P95', type: 'line', values: timeseries.buckets.map(b => b.p95), dashed: true, dimmed: true },
              ]"
              :bucket-size="timeseries.bucket_size"
              :format-value="v => formatDuration(v)"
            />
          </div>
        </div>

        <!-- This person's traces -->
        <template v-if="userMode">
          <div class="data-list-scroll" tabindex="0" role="region" aria-label="Traces">
            <div class="tx-list tx-list--trace">
              <div class="txrow txrow--header txrow--trace">
                <span>Time</span>
                <span>Op</span>
                <span>Transaction</span>
                <span>Project</span>
                <span>Duration</span>
                <span>Status</span>
              </div>
              <template v-if="isLoading">
                <div v-for="i in 6" :key="i" class="txrow txrow--trace" aria-hidden="true">
                  <span class="ghost ghost--bar" style="width:70px" />
                  <span class="ghost ghost--pill" style="width:40px;height:20px" />
                  <span class="ghost ghost--bar" :style="{ width: ['72%','55%','83%','61%','78%','68%'][i-1] }" />
                  <span class="ghost ghost--bar" style="width:70px" />
                  <span class="ghost ghost--bar" style="width:40px" />
                  <span class="ghost ghost--pill" style="width:36px" />
                </div>
              </template>
              <RouterLink
                v-for="t in traces"
                :key="t.id"
                class="txrow txrow--trace"
                :to="{ name: 'transaction-detail', params: { id: t.id }, query: investigationQuery(investigation) }"
              >
                <span class="mono" style="font-size: 11.5px; color: var(--text-3); white-space: nowrap">{{ formatRel(t.start_timestamp) }}</span>
                <span class="optag" :class="opClass(t.op)">{{ (t.op || 'txn').split('.')[0] }}</span>
                <span class="mono" style="color: var(--text-1); white-space: nowrap; overflow: hidden; text-overflow: ellipsis;" :title="t.transaction">{{ t.transaction }}</span>
                <span class="projtag" :title="projectName(t.project_id)">{{ projectName(t.project_id) }}</span>
                <span class="tx-num-cell">{{ formatDuration(t.duration_ms) }}</span>
                <span class="statuspill" :class="t.status === 'ok' ? 'statuspill--resolved' : 'statuspill--open'">{{ spanStatusLabel(t.status) }}</span>
              </RouterLink>
            </div>
          </div>
          <div v-if="traces.length > 0" class="list-footer">
            <span class="list-footer__count">{{ traces.length.toLocaleString() }} trace{{ traces.length === 1 ? '' : 's' }}</span>
            <button v-if="tracesHasMore" class="btn" :disabled="loadingMoreTraces" @click="loadMoreTraces">
              {{ loadingMoreTraces ? 'Loading…' : 'Load more' }}
            </button>
          </div>
        </template>

        <!-- Fleet summary table -->
        <div v-else class="data-list-scroll" tabindex="0" role="region" aria-label="Transactions">
          <div class="tx-list">
            <div class="txrow txrow--header">
              <span>Op</span>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'transaction' }" @click="toggleSort('transaction')">
                Transaction <em class="col-sort__icon">{{ sortIcon('transaction') }}</em>
              </button>
              <span>Project</span>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'sample_count' }" @click="toggleSort('sample_count')">
                Count <em class="col-sort__icon">{{ sortIcon('sample_count') }}</em>
              </button>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'tpm' }" @click="toggleSort('tpm')">
                TPM <em class="col-sort__icon">{{ sortIcon('tpm') }}</em>
              </button>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'p50' }" @click="toggleSort('p50')">
                P50 <em class="col-sort__icon">{{ sortIcon('p50') }}</em>
              </button>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'p95' }" @click="toggleSort('p95')">
                P95 <em class="col-sort__icon">{{ sortIcon('p95') }}</em>
              </button>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'apdex' }" @click="toggleSort('apdex')">
                Apdex <em class="col-sort__icon">{{ sortIcon('apdex') }}</em>
              </button>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'failure_rate' }" @click="toggleSort('failure_rate')">
                Failure % <em class="col-sort__icon">{{ sortIcon('failure_rate') }}</em>
              </button>
              <button class="col-sort" :class="{ 'col-sort--active': sortCol === 'time_spent_ms' }" style="justify-content: flex-end" @click="toggleSort('time_spent_ms')">
                Time spent <em class="col-sort__icon">{{ sortIcon('time_spent_ms') }}</em>
              </button>
            </div>

            <template v-if="isLoading">
              <div v-for="i in 6" :key="i" class="txrow" aria-hidden="true">
                <span class="ghost ghost--pill" style="width:40px;height:20px" />
                <span class="ghost ghost--bar" :style="{ width: ['72%','55%','83%','61%','78%','68%'][i-1] }" />
                <span class="ghost ghost--bar" style="width:70px" />
                <span class="ghost ghost--bar" style="width:32px" />
                <span class="ghost ghost--bar" style="width:48px" />
                <span class="ghost ghost--bar" style="width:32px" />
                <span class="ghost ghost--bar" style="width:32px" />
                <span class="ghost ghost--bar" style="width:28px" />
                <span class="ghost ghost--bar" style="width:24px" />
                <span class="ghost ghost--bar" style="width:40px" />
              </div>
            </template>
            <template v-else>
              <RouterLink
                v-for="(s, i) in summaries"
                :key="`${s.transaction}-${s.op}-${s.project_id}-${i}`"
                class="txrow"
                :to="{ name: 'transaction-profile', query: { ...investigationQuery(investigation), name: s.transaction, op: s.op, project_id: s.project_id } }"
              >
                <span class="optag" :class="opClass(s.op)">{{ s.op.split('.')[0] }}</span>
                <span class="mono" style="color: var(--text-1); white-space: nowrap; overflow: hidden; text-overflow: ellipsis;" :title="s.transaction">{{ s.transaction }}</span>
                <span class="projtag" :title="projectName(s.project_id)">{{ projectName(s.project_id) }}</span>
                <span class="tx-num-cell">{{ s.sample_count.toLocaleString() }}</span>
                <span class="tx-num-cell">{{ formatRate(s.tpm) }}</span>
                <span class="tx-num-cell tx-num-cell--stat">
                  <span>{{ formatDuration(s.p50) }}</span>
                  <span v-if="getDelta(s, 'p50')" class="tx-delta" :class="getDelta(s, 'p50')!.cls" :title="`vs. prev ${perf.windowHrs}`">{{ getDelta(s, 'p50')!.label }}</span>
                </span>
                <span class="tx-num-cell tx-num-cell--stat">
                  <span>{{ formatDuration(s.p95) }}</span>
                  <span v-if="getDelta(s, 'p95')" class="tx-delta" :class="getDelta(s, 'p95')!.cls" :title="`vs. prev ${perf.windowHrs}`">{{ getDelta(s, 'p95')!.label }}</span>
                </span>
                <span class="tx-num-cell" :class="apdexClass(s.apdex)">{{ s.apdex.toFixed(2) }}</span>
                <span class="tx-num-cell" :class="failureClass(s.failure_rate)">{{ formatFraction(s.failure_rate) }}</span>
                <span class="tx-num-cell tx-num-cell--right">{{ formatTimeSpent(s.time_spent_ms) }}</span>
              </RouterLink>
            </template>
          </div>
        </div>
      </template>
    </template>
  </div>
</template>
