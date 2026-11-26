import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick, reactive } from 'vue'
import type { Project } from '@/api/types'

const pushMock = vi.fn()
const routePath = reactive({ path: '/issues' })

afterEach(() => vi.unstubAllGlobals())

// Stub that passes attrs through so aria-current is testable
const globalStubsWithAttrs = {
  stubs: {
    RouterLink: { template: '<a v-bind="$attrs"><slot /></a>', inheritAttrs: false },
    BrandMark: { template: '<span />' },
    Icon: { template: '<span />' },
  },
}

vi.mock('vue-router', () => ({
  useRoute: vi.fn(() => routePath),
  useRouter: vi.fn(() => ({ push: pushMock })),
}))

vi.mock('@/api/client', () => ({
  apiFetch: vi.fn().mockResolvedValue(undefined),
}))

vi.mock('@/composables/usePushNotifications', () => ({
  forgetPushOnThisDevice: vi.fn(() => Promise.resolve()),
  pushEndpointOnThisDevice: vi.fn(() => Promise.resolve(null)),
}))

vi.mock('@/stores/ui', () => ({
  useUiStore: vi.fn(),
}))

vi.mock('@/stores/projects', () => ({
  useProjectsStore: vi.fn(),
}))

// The navigation counts come from the briefing's queries; tests set them directly.
const attention = vi.hoisted(() => ({ monitors: { value: 0 }, issues: { value: 0 }, regressed: { value: 0 } }))
vi.mock('@/composables/useBriefingData', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/composables/useBriefingData')>()),
  useAttentionCounts: vi.fn(() => attention),
}))

import Navbar from '../Navbar.vue'
import { useUiStore } from '@/stores/ui'
import { useProjectsStore } from '@/stores/projects'
import { useAuthStore } from '@/stores/auth'
import { apiFetch } from '@/api/client'
import { forgetPushOnThisDevice, pushEndpointOnThisDevice } from '@/composables/usePushNotifications'

function makeProject(id: string, name: string, slug = id): Project {
  return {
    id, name, public_key: id, slug, passthrough_dsn: null, scrub_fields: [], profiling_enabled: false,
    scrub_patterns: [], created_at: '', event_count: 0, events_24h: 0, storage_bytes: 0, log_count: 0, tx_count: 0,
  }
}

const globalStubs = {
  stubs: {
    RouterLink: { template: '<a :href="$attrs.to"><slot /></a>' },
    BrandMark: { template: '<span />' },
    Icon: { template: '<span />' },
  },
}

function makeWrapper(projects: Project[] = [], selectedIds: string[] = [], options: { attachTo?: HTMLElement; theme?: 'light' | 'dark' } = {}) {
  const toggleProject = vi.fn()
  const setSelected = vi.fn()
  const toggleTheme = vi.fn()
  const openCmd = vi.fn()

  vi.mocked(useUiStore).mockReturnValue({
    cmdOpen: false,
    theme: null,
    resolvedTheme: options.theme ?? 'light',
    toggleTheme,
    openCmd,
    closeCmd: vi.fn(),
  } as any)

  vi.mocked(useProjectsStore).mockReturnValue({
    projects,
    selectedIds,
    setSelected,
    toggleProject,
  } as any)

  return mount(Navbar, { attachTo: options.attachTo, global: globalStubs })
}

beforeEach(() => {
  routePath.path = '/issues'
  pushMock.mockReset()
  vi.mocked(useUiStore).mockReset()
  vi.mocked(useProjectsStore).mockReset()
  vi.mocked(apiFetch).mockResolvedValue(undefined)
})

describe('Navbar', () => {
  describe('filterLabel computed', () => {
    it('shows "No projects" when the project list is empty', () => {
      const wrapper = makeWrapper([], [])
      expect(wrapper.find('.nav__projects-trigger').text()).toContain('No projects')
    })

    it('keeps a projects icon and an accessible name for phones that hide the label', () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha')], [])
      const trigger = wrapper.find('.nav__projects-trigger')
      expect(trigger.find('.nav__projects-icon').exists()).toBe(true)
      expect(trigger.attributes('aria-label')).toBe('Filter projects: All projects')
    })

    it('shows "All projects" when no ids are selected', () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha')], [])
      expect(wrapper.find('.nav__projects-trigger').text()).toContain('All projects')
    })

    it('distinguishes an explicit project set from All projects', () => {
      const wrapper = makeWrapper(
        [makeProject('1', 'Alpha'), makeProject('2', 'Beta')],
        ['1', '2'],
      )
      expect(wrapper.find('.nav__projects-trigger').text()).toContain('2 projects')
    })

    it('shows the project name when exactly one id is selected', () => {
      const wrapper = makeWrapper(
        [makeProject('1', 'Alpha'), makeProject('2', 'Beta')],
        ['2'],
      )
      expect(wrapper.find('.nav__projects-trigger').text()).toContain('Beta')
    })

    it('shows "N projects" when multiple but not all ids are selected', () => {
      const wrapper = makeWrapper(
        [makeProject('1', 'A'), makeProject('2', 'B'), makeProject('3', 'C')],
        ['1', '2'],
      )
      expect(wrapper.find('.nav__projects-trigger').text()).toContain('2 projects')
    })
  })

  describe('project filter popover', () => {
    it('opens the popover on trigger click', async () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha')])
      expect(wrapper.find('.popover').exists()).toBe(false)
      await wrapper.find('.nav__projects-trigger').trigger('click')
      expect(wrapper.find('.popover').exists()).toBe(true)
    })

    it('lists all projects in the popover', async () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha'), makeProject('2', 'Beta')])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      const text = wrapper.find('.popover__list').text()
      expect(text).toContain('Alpha')
      expect(text).toContain('Beta')
    })

    it('shows the empty state when there are no projects', async () => {
      const wrapper = makeWrapper([])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      expect(wrapper.find('.popover-empty').exists()).toBe(true)
    })

    it('filters projects by search input', async () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha'), makeProject('2', 'Beta')])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      await wrapper.find('input[aria-label="Search projects"]').setValue('alpha')
      await nextTick()
      const items = wrapper.findAll('.popover__item')
      expect(items).toHaveLength(1)
      expect(items[0].text()).toContain('Alpha')
    })

    it('calls toggleProject when a project item is clicked', async () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha')])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      await wrapper.find('.popover__item').trigger('click')

      const { toggleProject } = vi.mocked(useProjectsStore).mock.results[0].value
      expect(toggleProject).toHaveBeenCalledWith('1')
    })

    it('calls setSelected([]) when the "All projects" footer button is clicked', async () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha')], ['1'])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      const allBtn = wrapper.findAll('.popover__footer button').find(
        (b) => b.text() === 'All projects',
      )!
      await allBtn.trigger('click')

      const { setSelected } = vi.mocked(useProjectsStore).mock.results[0].value
      expect(setSelected).toHaveBeenCalledWith([])
    })

    it('closes on mousedown outside', async () => {
      vi.mocked(useUiStore).mockReturnValue({
        cmdOpen: false, theme: null, resolvedTheme: 'light',
        toggleTheme: vi.fn(), openCmd: vi.fn(), closeCmd: vi.fn(),
      } as any)
      vi.mocked(useProjectsStore).mockReturnValue({
        projects: [makeProject('1', 'Alpha')], selectedIds: [],
        setSelected: vi.fn(), toggleProject: vi.fn(),
      } as any)
      const wrapper = mount(Navbar, { attachTo: document.body, global: globalStubs })

      await wrapper.find('.nav__projects-trigger').trigger('click')
      expect(wrapper.find('.popover').exists()).toBe(true)

      document.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
      await nextTick()

      expect(wrapper.find('.popover').exists()).toBe(false)
      wrapper.unmount()
    })
  })

  describe('theme toggle', () => {
    it('calls toggleTheme when the toggle button is clicked', async () => {
      const wrapper = makeWrapper()
      await wrapper.find('[aria-label="Toggle theme"]').trigger('click')

      const { toggleTheme } = vi.mocked(useUiStore).mock.results[0].value
      expect(toggleTheme).toHaveBeenCalled()
    })
  })

  describe('command palette trigger', () => {
    it('calls openCmd when the search button is clicked', async () => {
      const wrapper = makeWrapper()
      await wrapper.find('.nav__btn').trigger('click')

      const { openCmd } = vi.mocked(useUiStore).mock.results[0].value
      expect(openCmd).toHaveBeenCalled()
    })
  })

  describe('settings navigation', () => {
    it('navigates to /settings when the settings button is clicked', async () => {
      const wrapper = makeWrapper()
      const settingsBtn = wrapper.findAll('.nav__icon-btn').find(
        (b) => b.attributes('title') === 'Settings',
      )!
      await settingsBtn.trigger('click')
      expect(pushMock).toHaveBeenCalledWith('/settings')
    })
  })

  describe('logout', () => {
    it('calls the logout endpoint when the logout button is clicked', async () => {
      Object.defineProperty(window, 'location', {
        writable: true,
        value: { href: '' },
      })

      const wrapper = makeWrapper()
      const logoutBtn = wrapper.findAll('.nav__icon-btn').find(
        (b) => b.attributes('title') === 'Log out',
      )!
      await logoutBtn.trigger('click')
      await nextTick()

      expect(apiFetch).toHaveBeenCalledWith('/api/auth/logout', { method: 'POST', body: '{}' })
    })

    it('tells the server which push device to remove with the session', async () => {
      Object.defineProperty(window, 'location', { writable: true, value: { href: '' } })
      vi.mocked(pushEndpointOnThisDevice).mockResolvedValueOnce('https://fcm.googleapis.com/fcm/send/here')
      const wrapper = makeWrapper()
      await wrapper.findAll('.nav__icon-btn').find(b => b.attributes('title') === 'Log out')!.trigger('click')
      await vi.waitFor(() => expect(window.location.href).toBe('/login'))
      expect(apiFetch).toHaveBeenCalledWith('/api/auth/logout', {
        method: 'POST', body: JSON.stringify({ push_endpoint: 'https://fcm.googleapis.com/fcm/send/here' }),
      })
      // The browser drops its subscription after the server call.
      expect(vi.mocked(forgetPushOnThisDevice).mock.invocationCallOrder.at(-1)!).toBeGreaterThan(vi.mocked(apiFetch).mock.invocationCallOrder.at(-1)!)
    })
  })

  describe('project filter popover: empty state actions', () => {
    it('navigates to create-project URL and closes popover when Create project is clicked', async () => {
      const wrapper = makeWrapper([])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      expect(wrapper.find('.popover-empty').exists()).toBe(true)
      const createBtn = wrapper.find('.popover-empty .btn--primary')
      await createBtn.trigger('click')
      expect(pushMock).toHaveBeenCalledWith('/settings/projects?new=1')
      expect(wrapper.find('.popover').exists()).toBe(false)
    })

    it('tells a user restricted to their teams to ask for a team instead of offering to create a project', async () => {
      useAuthStore().setUser({ project_access: 'teams' } as any)
      const wrapper = makeWrapper([])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      const empty = wrapper.find('.popover-empty')
      expect(empty.text()).toContain("You don't have access to any projects yet")
      expect(empty.text()).toContain('Ask an admin to add you to a team.')
      expect(empty.find('.btn--primary').exists()).toBe(false)
    })

    it('closes the popover when the Done footer button is clicked', async () => {
      const wrapper = makeWrapper([makeProject('1', 'Alpha')])
      await wrapper.find('.nav__projects-trigger').trigger('click')
      expect(wrapper.find('.popover').exists()).toBe(true)
      const doneBtn = wrapper.findAll('.popover__footer button').find((b) => b.text() === 'Done')!
      await doneBtn.trigger('click')
      expect(wrapper.find('.popover').exists()).toBe(false)
    })
  })

  describe('mobile nav drawer', () => {
    // The drawer uses <Teleport to="body">, so it lives in document.body.
    // Each test unmounts its wrapper to prevent DOM leakage between tests.

    it('is hidden by default', () => {
      const wrapper = makeWrapper()
      expect(document.body.querySelector('.nav__mobile-drawer')).toBeNull()
      wrapper.unmount()
    })

    it('opens when the hamburger button is clicked', async () => {
      const wrapper = makeWrapper()
      await wrapper.find('.nav__hamburger').trigger('click')
      expect(document.body.querySelector('.nav__mobile-drawer')).not.toBeNull()
      wrapper.unmount()
    })

    it('closes when the hamburger button is clicked again', async () => {
      const wrapper = makeWrapper()
      await wrapper.find('.nav__hamburger').trigger('click')
      await wrapper.find('.nav__hamburger').trigger('click')
      expect(document.body.querySelector('.nav__mobile-drawer')).toBeNull()
      wrapper.unmount()
    })

    it('shows all nav links in the mobile drawer', async () => {
      const wrapper = makeWrapper()
      await wrapper.find('.nav__hamburger').trigger('click')
      const text = document.body.querySelector('.nav__mobile-drawer')!.textContent ?? ''
      expect(text).toContain('Dashboard')
      expect(text).toContain('Issues')
      expect(text).toContain('Monitors')
      expect(text).toContain('Releases')
      wrapper.unmount()
    })

    it('closes when the backdrop is clicked', async () => {
      const wrapper = makeWrapper()
      await wrapper.find('.nav__hamburger').trigger('click')
      const drawer = document.body.querySelector<HTMLElement>('.nav__mobile-drawer')!
      drawer.click()
      await nextTick()
      expect(document.body.querySelector('.nav__mobile-drawer')).toBeNull()
      wrapper.unmount()
    })
  })

  describe('desktop nav dropdowns', () => {
    function mountWithPath(path: string) {
      routePath.path = path
      vi.mocked(useUiStore).mockReturnValue({
        cmdOpen: false, theme: null, resolvedTheme: 'light',
        toggleTheme: vi.fn(), openCmd: vi.fn(), closeCmd: vi.fn(),
      } as any)
      vi.mocked(useProjectsStore).mockReturnValue({
        projects: [], selectedIds: [], setSelected: vi.fn(), toggleProject: vi.fn(),
      } as any)
      return mount(Navbar, { global: globalStubsWithAttrs })
    }

    describe('Performance dropdown', () => {
      it('renders a dropdown wrapper for Performance', () => {
        const wrapper = makeWrapper()
        const perfWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Performance'))
        expect(perfWrap).toBeDefined()
      })

      it('contains all five sub-items', () => {
        const wrapper = makeWrapper()
        const perfWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Performance'))!
        const labels = perfWrap.findAll('.nav__dropdown-item').map(i => i.text())
        expect(labels).toContain('Transactions')
        expect(labels).toContain('Queries')
        expect(labels).toContain('Caches')
        expect(labels).toContain('Jobs')
        expect(labels).toContain('Browser')
      })

      it.each([
        ['/performance/transactions', 'Transactions'],
        ['/performance/queries', 'Queries'],
        ['/performance/caches', 'Caches'],
        ['/performance/jobs', 'Jobs'],
        ['/performance/browser', 'Browser'],
      ])('marks %s item active on route %s', (path, label) => {
        const wrapper = mountWithPath(path)
        const perfWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Performance'))!
        const item = perfWrap.findAll('a').find(a => a.text() === label)!
        expect(item.classes()).toContain('nav__dropdown-item--active')
      })

      it('marks Transactions active on /transactions profile route', () => {
        const wrapper = mountWithPath('/transactions/profile')
        const perfWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Performance'))!
        const item = perfWrap.findAll('a').find(a => a.text() === 'Transactions')!
        expect(item.classes()).toContain('nav__dropdown-item--active')
      })

      it('does not mark other items active when Transactions is active', () => {
        const wrapper = mountWithPath('/performance/transactions')
        const perfWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Performance'))!
        const inactive = perfWrap.findAll('a').filter(a => a.text() !== 'Transactions')
        inactive.forEach(a => expect(a.classes()).not.toContain('nav__dropdown-item--active'))
      })
    })

    describe('Monitors dropdown', () => {
      it('renders a dropdown wrapper for Monitors', () => {
        const wrapper = makeWrapper()
        const monWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Monitors'))
        expect(monWrap).toBeDefined()
      })

      it('contains Cron and Uptime sub-items', () => {
        const wrapper = makeWrapper()
        const monWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Monitors'))!
        const labels = monWrap.findAll('.nav__dropdown-item').map(i => i.text())
        expect(labels).toContain('Cron')
        expect(labels).toContain('Uptime')
      })

      it.each([
        ['/monitors/cron', 'Cron'],
        ['/monitors/uptime', 'Uptime'],
      ])('marks %s item active on route %s', (path, label) => {
        const wrapper = mountWithPath(path)
        const monWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Monitors'))!
        const item = monWrap.findAll('a').find(a => a.text() === label)!
        expect(item.classes()).toContain('nav__dropdown-item--active')
      })

      it('does not mark Uptime active when on Cron route', () => {
        const wrapper = mountWithPath('/monitors/cron')
        const monWrap = wrapper.findAll('.nav__dropdown-wrap').find(w => w.text().includes('Monitors'))!
        const uptime = monWrap.findAll('a').find(a => a.text() === 'Uptime')!
        expect(uptime.classes()).not.toContain('nav__dropdown-item--active')
      })
    })

    describe('Settings dropdown', () => {
      it('renders a dropdown wrapper for Settings', () => {
        const wrapper = makeWrapper()
        const settingsWrap = wrapper.findAll('.nav__dropdown-wrap').find(w =>
          w.findAll('.nav__dropdown-item').some(i => i.text() === 'Overview')
        )
        expect(settingsWrap).toBeDefined()
      })

      it('contains all settings sub-items', () => {
        const wrapper = makeWrapper()
        const settingsWrap = wrapper.findAll('.nav__dropdown-wrap').find(w =>
          w.findAll('.nav__dropdown-item').some(i => i.text() === 'Overview')
        )!
        const labels = settingsWrap.findAll('.nav__dropdown-item').map(i => i.text())
        expect(labels).toContain('Overview')
        expect(labels).toContain('Projects')
        expect(labels).not.toContain('Alerts')
        expect(labels).toContain('Users')
        expect(labels).toContain('Teams')
        expect(labels).toContain('Audit')
        expect(labels).toContain('Tokens')
        expect(labels).toContain('Profile')
      })

      it.each([
        ['/settings/projects', 'Projects'],
        ['/settings/users', 'Users'],
        ['/settings/teams', 'Teams'],
        ['/settings/audit', 'Audit'],
        ['/settings/tokens', 'Tokens'],
        ['/settings/profile', 'Profile'],
      ])('marks %s item active on route %s', (path, label) => {
        const wrapper = mountWithPath(path)
        const settingsWrap = wrapper.findAll('.nav__dropdown-wrap').find(w =>
          w.findAll('.nav__dropdown-item').some(i => i.text() === 'Overview')
        )!
        const item = settingsWrap.findAll('a').find(a => a.text() === label)!
        expect(item.classes()).toContain('nav__dropdown-item--active')
      })

      it('marks Overview active on /settings/overview', () => {
        const wrapper = mountWithPath('/settings/overview')
        const settingsWrap = wrapper.findAll('.nav__dropdown-wrap').find(w =>
          w.findAll('.nav__dropdown-item').some(i => i.text() === 'Overview')
        )!
        const item = settingsWrap.findAll('a').find(a => a.text() === 'Overview')!
        expect(item.classes()).toContain('nav__dropdown-item--active')
      })

      it('marks Overview active on bare /settings route', () => {
        const wrapper = mountWithPath('/settings')
        const settingsWrap = wrapper.findAll('.nav__dropdown-wrap').find(w =>
          w.findAll('.nav__dropdown-item').some(i => i.text() === 'Overview')
        )!
        const item = settingsWrap.findAll('a').find(a => a.text() === 'Overview')!
        expect(item.classes()).toContain('nav__dropdown-item--active')
      })

      it('has a divider separating Profile from the rest', () => {
        const wrapper = makeWrapper()
        const settingsWrap = wrapper.findAll('.nav__dropdown-wrap').find(w =>
          w.findAll('.nav__dropdown-item').some(i => i.text() === 'Overview')
        )!
        expect(settingsWrap.find('.nav__dropdown-divider').exists()).toBe(true)
      })
    })
  })

  describe('dashboard nav link', () => {
    it('renders a Dashboard link in the nav', () => {
      const wrapper = makeWrapper()
      const links = wrapper.findAll('.nav__link')
      expect(links.some(l => l.text().includes('Dashboard'))).toBe(true)
    })

    it('sets aria-current="page" on the dashboard link when the route is /dashboard', () => {
      routePath.path = '/dashboard'
      vi.mocked(useUiStore).mockReturnValue({
        cmdOpen: false, theme: null, resolvedTheme: 'light',
        toggleTheme: vi.fn(), openCmd: vi.fn(), closeCmd: vi.fn(),
      } as any)
      vi.mocked(useProjectsStore).mockReturnValue({
        projects: [], selectedIds: [], setSelected: vi.fn(), toggleProject: vi.fn(),
      } as any)
      const wrapper = mount(Navbar, { global: globalStubsWithAttrs })
      const dashLink = wrapper.findAll('a').find(l => l.text().includes('Dashboard'))
      expect(dashLink?.attributes('aria-current')).toBe('page')
    })

    it('does not set aria-current on the dashboard link when on another route', () => {
      // routePath.path is '/issues' from beforeEach
      vi.mocked(useUiStore).mockReturnValue({
        cmdOpen: false, theme: null, resolvedTheme: 'light',
        toggleTheme: vi.fn(), openCmd: vi.fn(), closeCmd: vi.fn(),
      } as any)
      vi.mocked(useProjectsStore).mockReturnValue({
        projects: [], selectedIds: [], setSelected: vi.fn(), toggleProject: vi.fn(),
      } as any)
      const wrapper = mount(Navbar, { global: globalStubsWithAttrs })
      const dashLink = wrapper.findAll('a').find(l => l.text().includes('Dashboard'))
      expect(dashLink?.attributes('aria-current')).toBeUndefined()
    })
  })
})


describe('responsive navigation interactions', () => {
  it('focuses the first link on opening and returns focus on Escape', async () => {
    const wrapper = makeWrapper([], [], { attachTo: document.body })
    await wrapper.find('.nav__hamburger').trigger('click')
    await nextTick()
    expect(document.activeElement).toBe(document.querySelector('.nav__mobile-link'))
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown' }))
    await nextTick()
    expect(wrapper.find('.nav__hamburger').attributes('aria-expanded')).toBe('true')
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await nextTick()
    expect(document.querySelector('.nav__mobile-drawer')).toBeNull()
    expect(document.activeElement).toBe(wrapper.find('.nav__hamburger').element)
  })

  it('dismisses the project filter with Escape when the menu is closed', async () => {
    const wrapper = makeWrapper()
    await wrapper.find('.nav__projects-trigger').trigger('click')
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await nextTick()
    expect(wrapper.find('.popover').exists()).toBe(false)
  })

  it('keeps the menu open below the desktop breakpoint and closes at 1200px', async () => {
    const wrapper = makeWrapper()
    await wrapper.find('.nav__hamburger').trigger('click')
    vi.stubGlobal('innerWidth', 1199)
    window.dispatchEvent(new Event('resize'))
    await nextTick()
    expect(document.querySelector('.nav__mobile-drawer')).not.toBeNull()
    vi.stubGlobal('innerWidth', 1200)
    window.dispatchEvent(new Event('resize'))
    await nextTick()
    expect(document.querySelector('.nav__mobile-drawer')).toBeNull()
  })

  it('ignores presses inside the menu and its trigger, but dismisses outside', async () => {
    const wrapper = makeWrapper([], [], { attachTo: document.body })
    const trigger = wrapper.find('.nav__hamburger')
    await trigger.trigger('click')
    document.querySelector('.nav__mobile-link')!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    await nextTick()
    expect(trigger.attributes('aria-expanded')).toBe('true')
    await trigger.trigger('mousedown')
    expect(trigger.attributes('aria-expanded')).toBe('true')
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    await nextTick()
    expect(trigger.attributes('aria-expanded')).toBe('false')
  })

  it('marks Alerts active in both navigation layouts and closes on selection', async () => {
    routePath.path = '/alerts'
    const wrapper = makeWrapper()
    const desktop = wrapper.findAll('.nav__link').find(link => link.text() === 'Alerts')!
    expect(desktop.attributes('href')).toBe('/alerts')
    expect(desktop.attributes('aria-current')).toBe('page')
    await wrapper.find('.nav__hamburger').trigger('click')
    const mobile = document.querySelector<HTMLAnchorElement>('.nav__mobile-link[href="/alerts"]')!
    expect(mobile.getAttribute('aria-current')).toBe('page')
    mobile.click()
    await nextTick()
    expect(document.querySelector('.nav__mobile-drawer')).toBeNull()
  })

  it('closes the menu when navigation happens elsewhere', async () => {
    const wrapper = makeWrapper()
    await wrapper.find('.nav__hamburger').trigger('click')
    routePath.path = '/alerts'
    await nextTick()
    expect(document.querySelector('.nav__mobile-drawer')).toBeNull()
  })

  it('shows only one of the project filter and navigation menu at a time', async () => {
    const wrapper = makeWrapper()
    await wrapper.find('.nav__projects-trigger').trigger('click')
    await wrapper.find('.nav__hamburger').trigger('click')
    expect(wrapper.find('.popover').exists()).toBe(false)
    await wrapper.find('.nav__projects-trigger').trigger('click')
    expect(document.querySelector('.nav__mobile-drawer')).toBeNull()
    expect(wrapper.find('.popover').exists()).toBe(true)
  })

  it.each(['light', 'dark'] as const)('offers the opposite theme in the %s mobile menu', async theme => {
    const wrapper = makeWrapper([], [], { theme })
    await wrapper.find('.nav__hamburger').trigger('click')
    const button = document.querySelector<HTMLButtonElement>('.nav__mobile-utility')!
    expect(button.textContent).toContain(theme === 'light' ? 'Switch to dark theme' : 'Switch to light theme')
    button.click()
    expect(vi.mocked(useUiStore).mock.results[0].value.toggleTheme).toHaveBeenCalledOnce()
  })

  it('logs out through the phone menu', async () => {
    Object.defineProperty(window, 'location', { writable: true, value: { href: '' } })
    const wrapper = makeWrapper()
    await wrapper.find('.nav__hamburger').trigger('click')
    const button = [...document.querySelectorAll<HTMLButtonElement>('.nav__mobile-utility')].find(button => button.textContent?.includes('Log out'))!
    button.click()
    await vi.waitFor(() => expect(window.location.href).toBe('/login'))
    expect(apiFetch).toHaveBeenCalledWith('/api/auth/logout', { method: 'POST', body: '{}' })
    expect(forgetPushOnThisDevice).toHaveBeenCalled()
  })

  it('removes global listeners when the navigation is unmounted', () => {
    const documentRemove = vi.spyOn(document, 'removeEventListener')
    const windowRemove = vi.spyOn(window, 'removeEventListener')
    const wrapper = makeWrapper()
    wrapper.unmount()
    expect(documentRemove).toHaveBeenCalledWith('mousedown', expect.any(Function))
    expect(documentRemove).toHaveBeenCalledWith('keydown', expect.any(Function))
    expect(windowRemove).toHaveBeenCalledWith('resize', expect.any(Function))
    documentRemove.mockRestore()
    windowRemove.mockRestore()
  })
})

it.each(['Dashboard', 'Issues', 'Performance', 'Logs', 'Monitors', 'Releases'])('closes the mobile drawer when navigating to %s', async (label) => {
  const wrapper = makeWrapper()
  await wrapper.find('.nav__hamburger').trigger('click')
  const link = Array.from(document.body.querySelectorAll<HTMLElement>('.nav__mobile-link')).find(el => el.textContent?.includes(label))!
  expect(link).toBeDefined()
  link.click()
  await nextTick()
  expect(document.body.querySelector('.nav__mobile-drawer')).toBeNull()
  wrapper.unmount()
})


describe('Navbar attention counts', () => {
  function mountWith(counts: { monitors: number; issues: number; regressed: number }) {
    attention.monitors.value = counts.monitors
    attention.issues.value = counts.issues
    attention.regressed.value = counts.regressed
    vi.mocked(useUiStore).mockReturnValue({ resolvedTheme: 'dark', toggleTheme: vi.fn(), openCmd: vi.fn() } as any)
    vi.mocked(useProjectsStore).mockReturnValue({ projects: [], selectedIds: [], toggleProject: vi.fn(), setSelected: vi.fn() } as any)
    return mount(Navbar, { global: globalStubsWithAttrs })
  }

  it('shows no counts when nothing needs attention', () => {
    const wrapper = mountWith({ monitors: 0, issues: 0, regressed: 0 })
    expect(wrapper.find('.nav__badge').exists()).toBe(false)
    expect(wrapper.find('.nav__hamburger-dot').exists()).toBe(false)
  })

  it('counts failing monitors in red and flags the menu button', () => {
    const wrapper = mountWith({ monitors: 3, issues: 0, regressed: 0 })
    const badge = wrapper.find('.nav__badge--danger')
    expect(badge.text()).toBe('3 failing')
    expect(wrapper.find('.nav__hamburger-dot').exists()).toBe(true)
    expect(wrapper.find('.nav__hamburger').attributes('aria-label')).toBe('Toggle navigation, 3 monitors failing')
  })

  it('counts new and regressed issues, amber when anything regressed', () => {
    const regressed = mountWith({ monitors: 0, issues: 5, regressed: 1 })
    expect(regressed.find('.nav__badge--warning').text()).toBe('5 new or regressed')
    regressed.unmount()
    const fresh = mountWith({ monitors: 0, issues: 120, regressed: 0 })
    expect(fresh.find('.nav__badge--accent').text()).toBe('99+ new or regressed')
  })
})
