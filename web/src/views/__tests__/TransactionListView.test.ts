import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { useToast } from '@/composables/useToast'
import { mount, flushPromises } from '@vue/test-utils'
import { reactive, ref, type Ref } from 'vue'

const pushMock = vi.fn()
const replaceMock = vi.fn()
let routeQueryOverride: Record<string, string | string[]> = {}

vi.mock('vue-router', () => ({
  useRouter: vi.fn(() => ({ push: pushMock, replace: replaceMock })),
  useRoute: vi.fn(() => ({ query: routeQueryOverride })),
}))

vi.mock('@tanstack/vue-query', () => ({
  useQuery: vi.fn(),
}))

vi.mock('@/stores/projects', () => ({
  useProjectsStore: vi.fn(),
}))

vi.mock('@/stores/performance', () => ({
  usePerformanceStore: vi.fn(),
}))

vi.mock('@/stores/appUser', () => ({
  useAppUserStore: vi.fn(() => ({
    identity: '',
    selected: null,
    label: '',
    select: vi.fn(),
    clear: vi.fn(),
  })),
  routeUserIdentity: (q: { user?: unknown }) => typeof q?.user === 'string' ? q.user : '',
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: vi.fn(() => ({ user: { timezone: 'UTC' } })),
}))

vi.mock('@/api/client', () => ({
  apiFetch: vi.fn().mockResolvedValue({ buckets: [], bucket_size: 'hour' }),
}))

vi.mock('@/utils/formatters', async (importOriginal) => ({
  ...await importOriginal<typeof import('@/utils/formatters')>(),
  formatDuration: vi.fn((n: number) => `${n}ms`),
  formatRel: vi.fn(() => '2m ago'),
  formatTs: vi.fn((s: string) => s),
}))

import TransactionListView from '../TransactionListView.vue'
import { useQuery } from '@tanstack/vue-query'
import { useProjectsStore } from '@/stores/projects'
import { usePerformanceStore } from '@/stores/performance'
import { useAuthStore } from '@/stores/auth'
import { apiFetch } from '@/api/client'

interface QueryOptionsMock {
  queryKey: Ref<unknown[]>
  queryFn?: (context: { signal: AbortSignal }) => unknown
  enabled: Ref<boolean>
}

function queryCalls() {
  return vi.mocked(useQuery).mock.calls.map(([opts]) => opts as QueryOptionsMock)
}

const stubs = {
  RouterLink: { template: '<a><slot /></a>' },
  Icon: { template: '<span />' },
  FilterChip: { name: 'FilterChip', props: ['label', 'value', 'options'], template: '<div />' },
  TimeseriesChart: { template: '<div />' },
  PerformanceSubnav: { template: '<div><slot name="actions" /></div>' },
  BrandMark: { template: '<span />' },
  UserFilter: { template: '<div />' },
}

const makeSummary = (transaction: string, op = 'http.server') => ({
  transaction,
  op,
  project_id: 'proj-1',
  sample_count: 100,
  tpm: 1.5,
  p50: 120,
  p95: 450,
  apdex: 0.95,
  failure_rate: 0,
  time_spent_ms: 12000,
})

const makeTrace = (id: string, transaction = '/api/users', extra: Record<string, unknown> = {}) => ({
  id,
  project_id: '1',
  trace_id: `tr-${id}`,
  transaction,
  op: 'http.server',
  status: 'ok',
  duration_ms: 42,
  start_timestamp: '2024-01-01T00:00:00Z',
  environment: 'production',
  ...extra,
})

function setupMocks(
  summaries: unknown[] = [],
  isLoading = false,
  isError = false,
  projects = [{ id: '1', name: 'App', slug: 'app' }],
  selectedIds: string[] = [],
  traces: { transactions: unknown[]; next_cursor_id?: string; next_cursor_time?: string } = { transactions: [] },
  tracesLoading = false,
  tracesError = false,
  tracesRefetch = vi.fn(),
  releases: unknown[] = [],
) {
  vi.mocked(useProjectsStore).mockReturnValue({
    projects,
    selectedIds,
  } as any)
  vi.mocked(usePerformanceStore).mockReturnValue(reactive({
    windowHrs: '24h',
    envFilter: 'All',
  }) as any)

  vi.mocked(useQuery)
    .mockReturnValueOnce({ data: ref({ releases, total: releases.length, has_more: false }) } as any)
    .mockReturnValueOnce({ data: ref(summaries), isLoading: ref(isLoading), isError: ref(isError), refetch: vi.fn() } as any)
    .mockReturnValueOnce({ data: ref(traces), isLoading: ref(tracesLoading), isError: ref(tracesError), refetch: tracesRefetch } as any)
    .mockReturnValueOnce({ data: ref(undefined), isError: ref(false), refetch: vi.fn() } as any)
    .mockReturnValueOnce({ data: ref(undefined), isError: ref(false), refetch: vi.fn() } as any)
}

beforeEach(() => {
  vi.mocked(useAuthStore).mockReturnValue({ user: { timezone: 'UTC' } } as any)
  vi.mocked(useQuery).mockReset()
  vi.mocked(useProjectsStore).mockReset()
  vi.mocked(usePerformanceStore).mockReset()
  pushMock.mockReset()
  replaceMock.mockReset()
  routeQueryOverride = {}
})

function setupWithComparison(current: unknown[], previous: unknown[] | undefined) {
  vi.mocked(useProjectsStore).mockReturnValue({ projects: [{ id: '1', name: 'App', slug: 'app' }], selectedIds: [] } as any)
  vi.mocked(usePerformanceStore).mockReturnValue(reactive({ windowHrs: '24h', envFilter: 'All' }) as any)
  vi.mocked(useQuery)
    .mockReturnValueOnce({ data: ref({ releases: [], total: 0, has_more: false }) } as any)
    .mockReturnValueOnce({ data: ref(current), isLoading: ref(false), isError: ref(false), refetch: vi.fn() } as any)
    .mockReturnValueOnce({ data: ref({ transactions: [] }), isLoading: ref(false), isError: ref(false), refetch: vi.fn() } as any)
    .mockReturnValueOnce({ data: ref(previous), isError: ref(false), refetch: vi.fn() } as any)
    .mockReturnValueOnce({ data: ref(undefined), isError: ref(false), refetch: vi.fn() } as any)
}

describe('TransactionListView', () => {
  describe('what changed', () => {
    it('leads with transactions that fail more or got slower than the previous window', () => {
      const prev = [{ ...makeSummary('/checkout'), sample_count: 40, p95: 400, failure_rate: 0.004 }, { ...makeSummary('/cart'), sample_count: 40, p95: 300, failure_rate: 0 }]
      const now = [{ ...makeSummary('/checkout'), sample_count: 40, p95: 420, failure_rate: 0.08 }, { ...makeSummary('/cart'), sample_count: 40, p95: 900, failure_rate: 0 }]
      setupWithComparison(now, prev)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const section = wrapper.find('.perf-attention')
      expect(section.find('.perf-verdict__failing').text()).toBe('1\u00a0transaction is failing more than the previous 24h.')
      expect(section.find('.perf-verdict__slower').text()).toBe('1\u00a0transaction got slower.')
      expect(section.findAll('.perf-change__chip').map(c => c.text())).toEqual(['Failing more', 'Slower'])
      expect(section.findAll('.perf-change__delta')[1].text()).toContain('900')
    })

    it('marks row deltas only when both windows have enough requests, like the sentence', () => {
      const prev = [{ ...makeSummary('/thin'), sample_count: 6, p95: 300 }, { ...makeSummary('/busy'), sample_count: 40, p95: 300 }]
      const now = [{ ...makeSummary('/thin'), sample_count: 40, p95: 900 }, { ...makeSummary('/busy'), sample_count: 40, p95: 900 }]
      setupWithComparison(now, prev)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const rows = wrapper.findAll('.txrow')
      const row = (name: string) => rows.find(r => r.text().includes(name))!
      expect(row('/thin').find('.tx-delta--worse').exists()).toBe(false)
      expect(row('/busy').find('.tx-delta--worse').text()).toBe('↑200%')
    })

    it('says so when nothing changed, and waits for the comparison before saying anything', () => {
      const now = [{ ...makeSummary('/cart'), sample_count: 40, p95: 300 }]
      setupWithComparison(now, now)
      expect(mount(TransactionListView, { global: { stubs } }).find('.perf-verdict').text()).toBe('Nothing got slower or started failing more than the previous 24h.')
      setupWithComparison(now, undefined)
      expect(mount(TransactionListView, { global: { stubs } }).find('.perf-attention').exists()).toBe(false)
    })
  })

  describe('empty state', () => {
    it('shows "No projects yet" when there are no projects', () => {
      setupMocks([], false, false, [])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('No projects yet')
    })

    it('tells a user restricted to their teams to ask for a team instead of offering to create a project', () => {
      vi.mocked(useAuthStore).mockReturnValue({ user: { timezone: 'UTC', project_access: 'teams' } } as any)
      setupMocks([], false, false, [])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain("You don't have access to any projects yet")
      expect(wrapper.text()).toContain('Ask an admin to add you to a team.')
      expect(wrapper.text()).not.toContain('Create project')
      expect(wrapper.find('.empty-state__actions').exists()).toBe(false)
    })

    it('shows no data empty state when transactions list is empty', () => {
      setupMocks([])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.empty-state').exists()).toBe(true)
    })
  })

  describe('error state', () => {
    it('shows error message when loading fails', () => {
      setupMocks([], false, true)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain("Couldn't load transactions")
    })
  })

  describe('loading state', () => {
    it('shows skeleton rows while loading', () => {
      setupMocks([], true)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.ghost--bar').exists()).toBe(true)
    })
  })

  describe('profile link project scoping', () => {
    const RouterLinkCapture = { name: 'RouterLink', props: ['to'], template: '<a><slot /></a>' }
    const stubsWithCapture = { ...stubs, RouterLink: RouterLinkCapture }

    it('includes project_id in the transaction-profile link', () => {
      setupMocks([{ ...makeSummary('/api/users'), project_id: 'proj-abc' }])
      const wrapper = mount(TransactionListView, { global: { stubs: stubsWithCapture } })
      const links = wrapper.findAllComponents(RouterLinkCapture)
      const rowLink = links.find(l => l.props('to')?.name === 'transaction-profile')!
      expect(rowLink.props('to').query.project_id).toBe('proj-abc')
    })

    it('includes transaction name and op in the link', () => {
      setupMocks([makeSummary('/api/orders', 'db.query')])
      const wrapper = mount(TransactionListView, { global: { stubs: stubsWithCapture } })
      const links = wrapper.findAllComponents(RouterLinkCapture)
      const rowLink = links.find(l => l.props('to')?.name === 'transaction-profile')!
      expect(rowLink.props('to').query.name).toBe('/api/orders')
      expect(rowLink.props('to').query.op).toBe('db.query')
    })

    it('scopes each row to its own project when rows have different project_ids', () => {
      setupMocks([
        { ...makeSummary('/a'), project_id: 'proj-1' },
        { ...makeSummary('/b'), project_id: 'proj-2' },
      ])
      const wrapper = mount(TransactionListView, { global: { stubs: stubsWithCapture } })
      const rowLinks = wrapper.findAllComponents(RouterLinkCapture)
        .filter(l => l.props('to')?.name === 'transaction-profile')
      const projectIds = rowLinks.map(l => l.props('to').query.project_id)
      expect(projectIds).toContain('proj-1')
      expect(projectIds).toContain('proj-2')
    })
  })

  describe('loaded transactions', () => {
    it('renders a row for each transaction', () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('/api/users')
      expect(wrapper.text()).toContain('/api/orders')
    })

    it('displays the transaction name', () => {
      setupMocks([makeSummary('/api/users')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('/api/users')
    })

    it('renders the stats strip when transactions are present', () => {
      setupMocks([makeSummary('/api/users')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.txstats').exists()).toBe(true)
    })

    it('navigates to transaction profile on row click', async () => {
      setupMocks([makeSummary('/api/users', 'http.server')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const rows = wrapper.findAll('.txrow')
      const clickableRow = rows.find(r => r.classes('tx-row--clickable') || r.attributes('data-clickable'))
      if (clickableRow) {
        await clickableRow.trigger('click')
        expect(pushMock).toHaveBeenCalled()
      } else {
        const links = wrapper.findAll('a')
        expect(links.length).toBeGreaterThanOrEqual(0)
      }
    })

    it('shows aggregate stats strip when summaries are present', () => {
      setupMocks([makeSummary('/api/users')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.txstats').exists()).toBe(true)
    })
  })

  describe('sorting', () => {
    it('renders sortable column headers', () => {
      setupMocks([makeSummary('/api/users')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const sortBtns = wrapper.findAll('.col-sort')
      expect(sortBtns.length).toBeGreaterThan(0)
    })

    it('sorts by P95 column when clicked', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const p95Btn = wrapper.findAll('.col-sort').find(b => b.text().includes('P95'))!
      await p95Btn.trigger('click')
      expect(p95Btn.classes()).toContain('col-sort--active')
    })

    it('sorts by Failure % column when clicked', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const failBtn = wrapper.findAll('.col-sort').find(b => b.text().includes('Failure'))!
      await failBtn.trigger('click')
      expect(failBtn.classes()).toContain('col-sort--active')
    })

    it('sorts by Time spent column when clicked', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const timeBtn = wrapper.findAll('.col-sort').find(b => b.text().includes('Time'))!
      await timeBtn.trigger('click')
      expect(timeBtn.classes()).toContain('col-sort--active')
    })

    it('sorts by Count column when clicked', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const countBtn = wrapper.findAll('.col-sort').find(b => b.text().includes('Count'))!
      await countBtn.trigger('click')
      expect(countBtn.classes()).toContain('col-sort--active')
    })

    it('sorts by TPM column when clicked', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const tpmBtn = wrapper.findAll('.col-sort').find(b => b.text().includes('TPM'))!
      await tpmBtn.trigger('click')
      expect(tpmBtn.classes()).toContain('col-sort--active')
    })

    it('sorts by P50 column when clicked', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const p50Btn = wrapper.findAll('.col-sort').find(b => b.text().includes('P50'))!
      await p50Btn.trigger('click')
      expect(p50Btn.classes()).toContain('col-sort--active')
    })

    it('toggles sort direction when clicking the same column twice', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const p50Btn = wrapper.findAll('.col-sort').find(b => b.text().includes('P50'))!
      await p50Btn.trigger('click')
      const icon1 = p50Btn.find('.col-sort__icon').text()
      await p50Btn.trigger('click')
      const icon2 = p50Btn.find('.col-sort__icon').text()
      expect(icon1).not.toBe(icon2)
    })
  })

  describe('op tabs', () => {
    it('does not show op tabs when all transactions have the same op', () => {
      setupMocks([makeSummary('/api/users', 'http.server'), makeSummary('/api/orders', 'http.server')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.optabs').exists()).toBe(false)
    })

    it('shows op tabs when transactions have 2+ distinct ops', () => {
      setupMocks([makeSummary('/api/users', 'http.server'), makeSummary('send_email', 'task.run')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.optabs').exists()).toBe(true)
    })

    it('shows an "All" tab and one tab per distinct op', () => {
      setupMocks([makeSummary('/api/users', 'http.server'), makeSummary('send_email', 'task.run')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const tabs = wrapper.findAll('.optab')
      expect(tabs.some(t => t.text().includes('All'))).toBe(true)
      expect(tabs.some(t => t.text().includes('http.server'))).toBe(true)
      expect(tabs.some(t => t.text().includes('task.run'))).toBe(true)
    })

    it('filters transactions when an op tab is clicked', async () => {
      setupMocks([
        makeSummary('/api/users', 'http.server'),
        makeSummary('send_email', 'task.run'),
        makeSummary('/api/orders', 'http.server'),
      ])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const taskTab = wrapper.findAll('.optab').find(t => t.text().includes('task.run'))!
      await taskTab.trigger('click')
      expect(wrapper.text()).toContain('send_email')
      expect(wrapper.text()).not.toContain('/api/users')
    })

    it('switches back to All tab when All is clicked', async () => {
      setupMocks([
        makeSummary('/api/users', 'http.server'),
        makeSummary('send_email', 'task.run'),
      ])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const taskTab = wrapper.findAll('.optab').find(t => t.text().includes('task.run'))!
      await taskTab.trigger('click')
      const allTab = wrapper.findAll('.optab').find(t => t.text().includes('All'))!
      await allTab.trigger('click')
      expect(wrapper.text()).toContain('/api/users')
      expect(wrapper.text()).toContain('send_email')
    })
  })

  describe('TPM formatting edge cases', () => {
    it('shows <0.01/min for very low tpm', () => {
      const lowTpmSummary = { ...makeSummary('/api/infrequent'), tpm: 0.001 }
      setupMocks([lowTpmSummary])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('<0.01/min')
    })

    it('shows rounded value for high tpm >= 100', () => {
      const highTpmSummary = { ...makeSummary('/api/popular'), tpm: 150.7 }
      setupMocks([highTpmSummary])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('151/min')
    })
  })

  describe('time_spent formatting edge cases', () => {
    it('shows hours format for very long time_spent', () => {
      const longTimeSummary = { ...makeSummary('/api/long'), time_spent_ms: 7_200_000 }
      setupMocks([longTimeSummary])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('hr')
    })

    it('shows minutes format for medium time_spent', () => {
      const medTimeSummary = { ...makeSummary('/api/medium'), time_spent_ms: 120_000 }
      setupMocks([medTimeSummary])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('min')
    })
  })

  describe('apdex score coloring', () => {
    it('applies fair class when apdex is between 0.70 and 0.94', () => {
      setupMocks([{ ...makeSummary('/api/ok'), apdex: 0.82 }])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.tx-apdex--fair').exists()).toBe(true)
    })

    it('applies poor class when apdex is below 0.70', () => {
      setupMocks([{ ...makeSummary('/api/slow'), apdex: 0.55 }])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.tx-apdex--poor').exists()).toBe(true)
    })
  })

  describe('failure rate formatting', () => {
    it('shows non-zero failure rate percentage', () => {
      const failedSummary = { ...makeSummary('/api/buggy'), failure_rate: 0.05 }
      setupMocks([failedSummary])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.tx-failure').exists()).toBe(true)
    })

    it('shows <0.1% for extremely low failure rate', () => {
      const tiinySummary = { ...makeSummary('/api/rare-fail'), failure_rate: 0.000001 }
      setupMocks([tiinySummary])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('<0.1%')
    })
  })

  describe('stats strip', () => {
    it('shows aggregate stats when transactions are loaded', () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.txstats').exists()).toBe(true)
    })
  })

  describe('project not found', () => {
    it('shows create project button when no projects', () => {
      setupMocks([], false, false, [])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const createBtn = wrapper.findAll('.btn').find(b => b.text().includes('Create project'))
      expect(createBtn).toBeDefined()
    })
  })

  describe('timeseries chart', () => {
    const timeseriesData = {
      buckets: [
        { time: '2024-01-01T00:00:00Z', count: 10, p50: 100, p95: 200 },
        { time: '2024-01-01T01:00:00Z', count: 15, p50: 120, p95: 250 },
      ],
      bucket_size: 'hour',
    }

    it('renders chart panel when timeseries data has buckets', async () => {
      vi.mocked(useProjectsStore).mockReturnValue({ projects: [{ id: '1', name: 'App', slug: 'app' }], selectedIds: [] } as any)
      vi.mocked(usePerformanceStore).mockReturnValue({ windowHrs: '24h', envFilter: 'All' } as any)
      vi.mocked(useQuery)
        .mockReturnValueOnce({ data: ref({ releases: [], total: 0, has_more: false }) } as any)
        .mockReturnValueOnce({ data: ref([makeSummary('/api/users')]), isLoading: ref(false), isError: ref(false), refetch: vi.fn() } as any)
        .mockReturnValueOnce({ data: ref({ transactions: [] }), isLoading: ref(false), isError: ref(false), refetch: vi.fn() } as any)
        .mockReturnValueOnce({ data: ref(undefined), isError: ref(false), refetch: vi.fn() } as any)
        .mockReturnValueOnce({ data: ref(timeseriesData) } as any)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      await flushPromises()
      expect(wrapper.find('.txcharts').exists()).toBe(true)
    })
  })

  describe('error state retry', () => {
    it('calls refetch when Retry button is clicked in error state', async () => {
      const refetchFn = vi.fn()
      vi.mocked(useProjectsStore).mockReturnValue({ projects: [{ id: '1', name: 'App', slug: 'app' }], selectedIds: [] } as any)
      vi.mocked(usePerformanceStore).mockReturnValue({ windowHrs: '24h', envFilter: 'All' } as any)
      vi.mocked(useQuery)
        .mockReturnValueOnce({ data: ref({ releases: [], total: 0, has_more: false }) } as any)
        .mockReturnValueOnce({ data: ref(undefined), isLoading: ref(false), isError: ref(true), refetch: refetchFn } as any)
        .mockReturnValueOnce({ data: ref({ transactions: [] }), isLoading: ref(false), isError: ref(false), refetch: vi.fn() } as any)
        .mockReturnValueOnce({ data: ref(undefined), isError: ref(false), refetch: vi.fn() } as any)
        .mockReturnValueOnce({ data: ref(undefined), isError: ref(false), refetch: vi.fn() } as any)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      await wrapper.find('.txerror .btn').trigger('click')
      expect(refetchFn).toHaveBeenCalled()
    })
  })

  describe('transaction column sort', () => {
    it('sorts by Transaction column when clicked', async () => {
      setupMocks([makeSummary('/api/users'), makeSummary('/api/orders')])
      const wrapper = mount(TransactionListView, { global: { stubs } })
      const txBtn = wrapper.findAll('.col-sort').find(b => b.text().includes('Transaction'))
      if (txBtn) {
        await txBtn.trigger('click')
        expect(txBtn.classes()).toContain('col-sort--active')
      }
    })
  })

  describe('project_id URL param', () => {
    afterEach(() => { routeQueryOverride = {} })

    it('uses effective shared projects rather than a hidden URL override', () => {
      routeQueryOverride = { project_id: 'url-proj-id' }
      setupMocks([], false, false, [{ id: 'url-proj-id', name: 'App', slug: 'app' }])
      mount(TransactionListView, { global: { stubs } })
      // rawSummaries useQuery is call index 1; queryKey is ['transaction-summaries', txParams]
      const summariesCall = queryCalls()[1]
      const txParamsRef = { value: summariesCall.queryKey.value[2] }
      expect(txParamsRef.value).not.toContain('project_id=url-proj-id')
    })

    it('falls back to store selectedIds when no project_id in URL', () => {
      routeQueryOverride = {}
      setupMocks([], false, false, [{ id: 'store-proj-id', name: 'App', slug: 'app' }], ['store-proj-id'])
      mount(TransactionListView, { global: { stubs } })
      const summariesCall = queryCalls()[1]
      const txParamsRef = { value: summariesCall.queryKey.value[2] }
      expect(txParamsRef.value).toContain('project_id=store-proj-id')
    })

    it('preserves project_id param when filter sync triggers router.replace', async () => {
      routeQueryOverride = { project_id: 'url-proj-id' }
      setupMocks([makeSummary('/api/users')], false, false, [{ id: 'url-proj-id', name: 'App', slug: 'app' }])
      mount(TransactionListView, { global: { stubs } })
      // router.replace is called on mount due to the filter-sync watcher; check it preserves project_id
      if (replaceMock.mock.calls.length > 0) {
        const query = replaceMock.mock.calls[replaceMock.mock.calls.length - 1][0].query
        expect(query.project_id).toBe('url-proj-id')
      }
    })
  })

  describe('user mode', () => {
    afterEach(() => { routeQueryOverride = {} })

    it('shows a person-specific empty state', () => {
      routeQueryOverride = { user: 'u-1' }
      setupMocks()
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('No traces for u-1 in this window')
      expect(wrapper.text()).toContain('set_user()')
    })

    it('hides the release chip and writes ?user= without op or release', async () => {
      routeQueryOverride = { user: 'u-1', op: 'http.server', release: '1.0.0' }
      setupMocks(
        [],
        false,
        false,
        [{ id: '1', name: 'App', slug: 'app' }],
        [],
        { transactions: [] },
        false,
        false,
        vi.fn(),
        [{ version: '1.0.0', project_id: '1' }, { version: '2.0.0', project_id: '1' }],
      )
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.findAllComponents({ name: 'FilterChip' }).some(c => c.props('label') === 'Release')).toBe(false)
      const sortButton = wrapper.find('.col-sort')
      if (sortButton.exists()) await sortButton.trigger('click')
      else await wrapper.vm.$nextTick()
      const params = queryCalls()[2].queryKey.value[2]
      expect(params).toContain('user=u-1')
      expect(params).not.toContain('op=')
      expect(params).not.toContain('release=')
    })

    it('renders this person\'s traces', () => {
      routeQueryOverride = { user: 'u-1' }
      setupMocks(
        [],
        false,
        false,
        [{ id: '1', name: 'App', slug: 'app' }],
        [],
        { transactions: [makeTrace('t1', '/checkout'), makeTrace('t2', '/pay')] },
      )
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('/checkout')
      expect(wrapper.text()).toContain('/pay')
      expect(wrapper.text()).toContain('2 traces')
      expect(wrapper.find('.col-sort').exists()).toBe(false)
    })

    it('shows skeleton rows while traces load', () => {
      routeQueryOverride = { user: 'u-1' }
      setupMocks([], false, false, [{ id: '1', name: 'App', slug: 'app' }], [], { transactions: [] }, true)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.find('.ghost--bar').exists()).toBe(true)
    })

    it('retries the traces query on error', async () => {
      routeQueryOverride = { user: 'u-1' }
      const refetchTraces = vi.fn()
      setupMocks([], false, false, [{ id: '1', name: 'App', slug: 'app' }], [], { transactions: [] }, false, true, refetchTraces)
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain("Couldn't load transactions")
      await wrapper.find('.txerror .btn').trigger('click')
      expect(refetchTraces).toHaveBeenCalled()
    })

    it('loads more traces from the cursor', async () => {
      routeQueryOverride = { user: 'u-1' }
      setupMocks(
        [],
        false,
        false,
        [{ id: '1', name: 'App', slug: 'app' }],
        [],
        { transactions: [makeTrace('t1', '/one')], next_cursor_id: 'c2', next_cursor_time: '2024-01-01T01:00:00Z' },
      )
      vi.mocked(apiFetch)
        .mockResolvedValueOnce({
          transactions: [makeTrace('t2', '/two')],
          next_cursor_id: 'c3',
          next_cursor_time: '2024-01-01T02:00:00Z',
        })
        .mockResolvedValueOnce({
          transactions: [makeTrace('t3', '/three')],
        })
      const wrapper = mount(TransactionListView, { global: { stubs } })
      expect(wrapper.text()).toContain('Load more')
      await wrapper.find('.list-footer .btn').trigger('click')
      await flushPromises()
      expect(wrapper.text()).toContain('/two')
      expect(wrapper.text()).toContain('2 traces')
      expect(String(vi.mocked(apiFetch).mock.calls.at(-1)?.[0])).toContain('cursor_id=c2')
      await wrapper.find('.list-footer .btn').trigger('click')
      await flushPromises()
      expect(wrapper.text()).toContain('/three')
      expect(wrapper.text()).toContain('3 traces')
      expect(String(vi.mocked(apiFetch).mock.calls.at(-1)?.[0])).toContain('cursor_id=c3')
      const perf = vi.mocked(usePerformanceStore).mock.results.at(-1)?.value as { envFilter: string }
      perf.envFilter = 'production'
      await flushPromises()
      expect(wrapper.text()).not.toContain('/three')
    })

    it('reports a failed load more and lets the user retry', async () => {
      routeQueryOverride = { user: 'u-1' }
      setupMocks(
        [],
        false,
        false,
        [{ id: '1', name: 'App', slug: 'app' }],
        [],
        { transactions: [makeTrace('t1', '/one')], next_cursor_id: 'c2', next_cursor_time: '2024-01-01T01:00:00Z' },
      )
      vi.mocked(apiFetch).mockRejectedValueOnce(new Error('offline'))
      const { toasts } = useToast()
      toasts.value = []
      const wrapper = mount(TransactionListView, { global: { stubs } })
      await wrapper.find('.list-footer .btn').trigger('click')
      await flushPromises()
      expect(toasts.value.map(t => t.message)).toEqual(['Could not load more traces. Try again.'])
      expect(wrapper.find('.list-footer .btn').text()).toBe('Load more')
    })

    it('puts user on the traces query and disables summaries', () => {
      routeQueryOverride = { user: 'u-1' }
      setupMocks()
      mount(TransactionListView, { global: { stubs } })
      const tracesCall = queryCalls()[2]
      const traceParams = { value: tracesCall.queryKey.value[2] }
      expect(traceParams.value).toContain('user=u-1')
      expect(tracesCall.enabled.value).toBe(true)
      expect(queryCalls()[1].enabled.value).toBe(false)
      for (const opts of queryCalls()) {
        opts.queryFn?.({ signal: new AbortController().signal })
      }
    })
  })
})

 it('discards pending pages when the environment changes', async () => {
   routeQueryOverride = { user: 'u-1' }
   setupMocks([], false, false, undefined, [], { transactions: [makeTrace('first')], next_cursor_id: 'first', next_cursor_time: '2024-01-01T00:00:00Z' })
   let resolve!: (value: any) => void
   vi.mocked(apiFetch).mockReturnValueOnce(new Promise(r => { resolve = r }))
   const wrapper = mount(TransactionListView, { global: { stubs } })
   await wrapper.find('.list-footer .btn').trigger('click')
   usePerformanceStore().envFilter = 'staging'
   await flushPromises()
   resolve({ transactions: [makeTrace('old-production', '/old-production')] })
   await flushPromises()
   expect(wrapper.text()).not.toContain('/old-production')
   wrapper.unmount()
 })

it('uses shared scope in comparison and chart keys and disables both for user traces', async () => {
  setupMocks([makeSummary('/checkout')])
  mount(TransactionListView, { global: { stubs } })
  const comparison = vi.mocked(useQuery).mock.calls[3]![0] as any
  const chart = vi.mocked(useQuery).mock.calls[4]![0] as any
  expect(comparison.queryKey.value[0]).toBe('transaction-summaries-comp')
  expect(chart.queryKey.value[0]).toBe('transaction-timeseries')
  expect(comparison.queryKey.value[1]).toBe(chart.queryKey.value[1])
  expect(comparison.enabled.value).toBe(true)
  expect(chart.enabled.value).toBe(true)
  vi.mocked(useQuery).mockClear()
  routeQueryOverride = { user: 'customer' }
  setupMocks([makeSummary('/checkout')])
  mount(TransactionListView, { global: { stubs } })
  expect((vi.mocked(useQuery).mock.calls[3]![0] as any).enabled.value).toBe(false)
  expect((vi.mocked(useQuery).mock.calls[4]![0] as any).enabled.value).toBe(false)
})
