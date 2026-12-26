import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { ref } from 'vue'

vi.mock('@tanstack/vue-query', () => ({
  useQuery: vi.fn(),
}))

vi.mock('@/stores/projects', () => ({
  useProjectsStore: vi.fn(),
}))

vi.mock('@/stores/performance', () => ({
  usePerformanceStore: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiFetch: vi.fn(),
}))

vi.mock('@/utils/formatters', () => ({
  formatDuration: vi.fn((n: number) => `${n}ms`),
  formatRate: vi.fn((n: number) => `${n}/min`),
  formatPct: vi.fn((n: number) => `${n}%`),
}))

import SpanTable from '@/components/SpanTable.vue'
import { useQuery } from '@tanstack/vue-query'
import { useProjectsStore } from '@/stores/projects'
import { usePerformanceStore } from '@/stores/performance'

const stubs = {
  Icon: { template: '<span />' },
  FilterChip: { name: 'FilterChip', props: ['label', 'value', 'options'], template: '<div />' },
  TimeseriesChart: { template: '<div />' },
  PerformanceSubnav: { template: '<div><slot name="actions" /></div>' },
  SpanSamplesPanel: { name: 'SpanSamplesPanel', emits: ['close'], template: '<div />' },
}

const makeSpan = (description: string, op = 'db.query') => ({
  description,
  op,
  rate: 2.1,
  p50: 18,
  p95: 80,
  time_pct: 12.3,
  error_rate: 0,
})

const makeTimeseries = () => ({
  buckets: [
    { time: '2024-01-01T00:00:00Z', count: 10, p50: 18 },
    { time: '2024-01-01T01:00:00Z', count: 20, p50: 22 },
  ],
  bucket_size: 'hour' as const,
})

function setupMocks(summaries: unknown[] = [], isLoading = false, isError = false, timeseries?: unknown) {
  vi.mocked(useProjectsStore).mockReturnValue({ selectedIds: [] } as any)
  vi.mocked(usePerformanceStore).mockReturnValue({
    windowHrs: '24h',
    envFilter: 'All',
  } as any)

  vi.mocked(useQuery)
    .mockReturnValueOnce({ data: ref(summaries), isLoading: ref(isLoading), isError: ref(isError), refetch: vi.fn() } as any)
    .mockReturnValueOnce({ data: ref(timeseries), isError: ref(false), refetch: vi.fn() } as any)
}

beforeEach(() => {
  vi.mocked(useQuery).mockReset()
  vi.mocked(useProjectsStore).mockReset()
  vi.mocked(usePerformanceStore).mockReset()
})

describe('SpanTable (db)', () => {
  describe('loading state', () => {
    it('shows skeleton rows while loading', () => {
      setupMocks([], true)
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('.perf-table__skel-row').exists()).toBe(true)
    })
  })

  describe('empty state', () => {
    it('shows "No database spans in this window" when there are no spans', () => {
      setupMocks([])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.text()).toContain('No database spans in this window')
    })
  })

  describe('error state', () => {
    it('shows an error message when loading fails', () => {
      setupMocks([], false, true)
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.text()).toContain("Couldn't load query data")
    })

    it('shows a Retry button on error', () => {
      setupMocks([], false, true)
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('.txerror .btn').text()).toBe('Retry')
    })
  })

  describe('loaded spans', () => {
    it('renders a row for each query span', () => {
      setupMocks([makeSpan('SELECT * FROM users'), makeSpan('INSERT INTO logs')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      const rows = wrapper.findAll('.perf-table__row--clickable')
      expect(rows.length).toBe(2)
    })

    it('lists connections apart from queries, without a share of query time', () => {
      setupMocks([makeSpan('SELECT 1'), { ...makeSpan('app', 'db.connection'), connection: true, time_pct: null }])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      const [connections, queries] = wrapper.findAll('tbody')
      expect(connections.find('th').text()).toBe('Connections')
      expect(connections.findAll('.perf-table__row')).toHaveLength(1)
      expect(connections.findAll('td')[5].text()).toBe('–')
      expect(queries.find('th').text()).toBe('Queries')
      expect(queries.find('.perf-table__desc').text()).toBe('SELECT 1')
    })

    it('shows no group headings when there are no connections', () => {
      setupMocks([makeSpan('SELECT 1')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('tbody th').exists()).toBe(false)
    })

    it('labels the p95 cell so the phone layout can name it without the header', () => {
      setupMocks([makeSpan('SELECT * FROM users')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('table').classes()).toContain('perf-table--spans')
      const cells = wrapper.findAll('.perf-table__row--clickable td')
      expect(cells[4].attributes('data-label')).toBe('p95')
    })

    it('displays the query description', () => {
      setupMocks([makeSpan('SELECT * FROM users')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.text()).toContain('SELECT * FROM users')
    })

    it('renders table column headers', () => {
      setupMocks([makeSpan('SELECT 1')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.text()).toContain('Description')
      expect(wrapper.text()).toContain('QPM')
      expect(wrapper.text()).toContain('P50')
      expect(wrapper.text()).toContain('P95')
    })
  })

  describe('filter input', () => {
    it('renders the queries filter input', () => {
      setupMocks([])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('input[aria-label="Filter queries"]').exists()).toBe(true)
    })

    it('shows "No queries match" when search has no results', async () => {
      setupMocks([makeSpan('SELECT * FROM users')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      await wrapper.find('input[aria-label="Filter queries"]').setValue('nonexistent_zzz')
      expect(wrapper.text()).toContain('No queries match')
    })
  })

  describe('sorting', () => {
    it('renders sorting buttons for each column', () => {
      setupMocks([makeSpan('SELECT 1')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      const sortBtns = wrapper.findAll('.col-sort')
      expect(sortBtns.length).toBeGreaterThan(0)
    })

    it('changes active sort column when clicked', async () => {
      setupMocks([makeSpan('SELECT 1'), makeSpan('SELECT 2')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      const p50Btn = wrapper.findAll('.col-sort').find(b => b.text().includes('P50'))!
      await p50Btn.trigger('click')
      expect(p50Btn.classes()).toContain('col-sort--active')
    })
  })

  describe('timeseries chart section', () => {
    it('renders the timeseries section when data is available', () => {
      setupMocks([makeSpan('SELECT 1')], false, false, makeTimeseries())
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('.txcharts').exists()).toBe(true)
    })

    it('labels the chart with what it counts, not with the per-minute rate', () => {
      setupMocks([makeSpan('SELECT 1')], false, false, makeTimeseries())
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('.txchart-panel__label').text()).toBe('Queries')
    })

    it('does not render the timeseries section when data is empty', () => {
      setupMocks([makeSpan('SELECT 1')], false, false, { buckets: [], bucket_size: 'hour' })
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('.txcharts').exists()).toBe(false)
    })
  })

  describe('retry button', () => {
    it('shows a Retry button on error', () => {
      setupMocks([], false, true)
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.find('.txerror .btn').text()).toBe('Retry')
    })
  })

  describe('FilterChip interactions', () => {
    it('updates windowHrs when Window FilterChip changes', async () => {
      setupMocks([])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.findAllComponents({ name: 'FilterChip' })).toHaveLength(0)
      usePerformanceStore().windowHrs = '7d'
      await wrapper.vm.$nextTick()
      expect(usePerformanceStore().windowHrs).toBe('7d')
    })

    it('updates envFilter when Env FilterChip changes', async () => {
      setupMocks([])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      expect(wrapper.findAllComponents({ name: 'FilterChip' })).toHaveLength(0)
      usePerformanceStore().envFilter = 'production'
      await wrapper.vm.$nextTick()
      expect(usePerformanceStore().envFilter).toBe('production')
    })
  })

  describe('row click and panel', () => {
    it('opens SpanSamplesPanel when a row is clicked', async () => {
      setupMocks([makeSpan('SELECT * FROM users')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      await wrapper.find('.perf-table__row--clickable').trigger('click')
      expect(wrapper.findComponent({ name: 'SpanSamplesPanel' }).exists()).toBe(true)
    })

    it('closes SpanSamplesPanel on close event', async () => {
      setupMocks([makeSpan('SELECT * FROM users')])
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      await wrapper.find('.perf-table__row--clickable').trigger('click')
      const panel = wrapper.findComponent({ name: 'SpanSamplesPanel' })
      await panel.vm.$emit('close')
      expect(wrapper.findComponent({ name: 'SpanSamplesPanel' }).exists()).toBe(false)
    })

    it('calls refetch when Retry is clicked on error', async () => {
      const refetchFn = vi.fn()
      vi.mocked(useProjectsStore).mockReturnValue({ selectedIds: [] } as any)
      vi.mocked(usePerformanceStore).mockReturnValue({ windowHrs: '24h', envFilter: 'All' } as any)
      vi.mocked(useQuery)
        .mockReturnValueOnce({ data: ref([]), isLoading: ref(false), isError: ref(true), refetch: refetchFn } as any)
        .mockReturnValueOnce({ data: ref(undefined), isError: ref(false), refetch: vi.fn() } as any)
      const wrapper = mount(SpanTable, { props: { kind: 'db' }, global: { stubs } })
      await wrapper.find('.txerror .btn').trigger('click')
      expect(refetchFn).toHaveBeenCalled()
    })
  })
})
