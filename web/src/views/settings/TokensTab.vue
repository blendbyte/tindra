<script setup lang="ts">
import { ref, computed } from 'vue'
import { useQuery, useMutation, useQueryClient } from '@tanstack/vue-query'
import { useToast } from '@/composables/useToast'
import { useClipboard } from '@/composables/useClipboard'
import { apiFetch } from '@/api/client'
import type { ApiToken } from '@/api/types'
import Icon from '@/components/Icon.vue'
import TokenAccessFields from './TokenAccessFields.vue'
import { TOKEN_ACCESS, tokenAccess, useFormatDate, usePermissions, useProjectByID, useProjects, useRowMenu, type TokenAccess } from './shared'

const { show: showToast } = useToast()
const { copy } = useClipboard()
const qc = useQueryClient()
const formatDate = useFormatDate()
const { canManageProjects } = usePermissions()
const { projects } = useProjects()
const projectByID = useProjectByID(projects)
const { openMenuId, toggleUserMenu, closeUserMenus } = useRowMenu()

const showTokenForm = ref(false)
const newTokenName = ref('')
const newTokenAccess = ref<TokenAccess>('read')
const pickedProject = ref('')
// The first project until one is picked, so the form shows what it will submit.
const newTokenProject = computed({
  get: () => pickedProject.value || (projects.value[0]?.id ?? ''),
  set: (id) => { pickedProject.value = id },
})
const canCreate = computed(() => !!newTokenName.value.trim() && (newTokenAccess.value === 'create' || !!newTokenProject.value))
// In days; 0 never expires.
const DEFAULT_EXPIRY = 365
const newTokenExpiry = ref(DEFAULT_EXPIRY)
const flashToken = ref<string | null>(null)

function resetTokenForm() {
  newTokenName.value = ''
  newTokenAccess.value = 'read'
  pickedProject.value = ''
  newTokenExpiry.value = DEFAULT_EXPIRY
}

function closeTokenForm() {
  showTokenForm.value = false
  resetTokenForm()
  flashToken.value = null
}

const { data: tokensData } = useQuery({
  queryKey: ['tokens'],
  queryFn: ({ signal }) => apiFetch<ApiToken[]>('/api/tokens', { signal }),
})
const tokens = computed(() => tokensData.value ?? [])

// A token either works inside one project or creates projects, never both.
type TokenBody =
  | { name: string; project_id: string; writable: boolean }
  | { name: string; create_projects: true }

function tokenBody(name: string, access: TokenAccess, project_id: string): TokenBody {
  if (access === 'create') return { name, create_projects: true }
  return { name, project_id, writable: access === 'write' }
}

const { mutate: createToken, isPending: creatingToken } = useMutation({
  mutationFn: (body: TokenBody & { expires_in_days: number }) =>
    apiFetch<{ token: string; meta: ApiToken }>('/api/tokens', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  onSuccess: (data) => {
    if (!data) return
    flashToken.value = data.token
    resetTokenForm()
    qc.invalidateQueries({ queryKey: ['tokens'] })
  },
  onError: (err) => {
    showToast(err instanceof Error ? err.message : 'Failed to create token.', 'error')
  },
})

const { mutate: revokeToken } = useMutation({
  mutationFn: ({ id }: { id: string; name: string }) =>
    apiFetch(`/api/tokens/${id}`, { method: 'DELETE' }),
  onSuccess: (_, { name }) => {
    qc.invalidateQueries({ queryKey: ['tokens'] })
    showToast(`"${name}" revoked`)
  },
  onError: (err) => {
    showToast(err instanceof Error ? err.message : 'Failed to revoke token.', 'error')
  },
})

const editingToken = ref<ApiToken | null>(null)
const editTokenName = ref('')
const editTokenProject = ref('')
const editTokenAccess = ref<TokenAccess>('read')

function openEditToken(t: ApiToken) {
  editingToken.value = t
  editTokenName.value = t.name
  editTokenProject.value = t.project_id
  editTokenAccess.value = tokenAccess(t)
  closeUserMenus()
}

function closeEditToken() {
  editingToken.value = null
}

const { mutate: updateToken, isPending: updatingToken } = useMutation({
  mutationFn: ({ id, ...body }: { id: string } & TokenBody) =>
    apiFetch<ApiToken>(`/api/tokens/${id}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    }),
  onSuccess: () => {
    qc.invalidateQueries({ queryKey: ['tokens'] })
    closeEditToken()
    showToast('Token updated')
  },
  onError: (err) => {
    showToast(err instanceof Error ? err.message : 'Failed to update token.', 'error')
  },
})

function submitEditToken(e: Event) {
  e.preventDefault()
  const name = editTokenName.value.trim()
  if (!editingToken.value || !name) return
  updateToken({ id: editingToken.value.id, ...tokenBody(name, editTokenAccess.value, editTokenProject.value) })
}

function submitCreate(e: Event) {
  e.preventDefault()
  if (!canCreate.value) return
  createToken({
    ...tokenBody(newTokenName.value.trim(), newTokenAccess.value, newTokenProject.value),
    expires_in_days: newTokenExpiry.value,
  })
}

function isExpired(t: ApiToken) {
  return !!t.expires_at && new Date(t.expires_at) <= new Date()
}

async function copyFlash() {
  // Keep the token on screen if copying failed; it is shown only once.
  if (await copy(flashToken.value!, 'Token copied to clipboard')) closeTokenForm()
}

function revoke(id: string, name: string) {
  revokeToken({ id, name })
  closeUserMenus()
}
</script>

<template>
  <div class="pane-head">
    <div>
      <div class="pane-head__title">API tokens</div>
      <div class="pane-head__sub">{{ tokens.length }} {{ tokens.length === 1 ? 'token' : 'tokens' }}</div>
    </div>
    <button v-if="canManageProjects && !showTokenForm" class="btn btn--primary" @click="showTokenForm = true">
      <Icon name="plus" :size="12" />
      Create token
    </button>
  </div>

  <form v-if="showTokenForm && canManageProjects" class="proj-card proj-card--form" style="margin-bottom: 16px" @submit="submitCreate">
    <div class="proj-card__head" style="cursor: default">
      <span class="platform-badge"><Icon name="key" :size="11" /></span>
      <div style="min-width: 0; flex: 1; font-size: var(--text-sm); font-weight: 500; color: var(--text-1)">New token</div>
      <button type="button" class="btn btn--ghost" style="padding: 2px 6px" aria-label="Close new token form" @click="closeTokenForm"><Icon name="x" :size="12" /></button>
    </div>
    <div class="proj-card__body">
      <template v-if="flashToken">
        <div class="token-flash">
          <code class="token-flash__val">{{ flashToken }}</code>
          <span class="token-flash__hint">Copy it now. You won't see it again.</span>
        </div>
        <div style="margin-top: 12px; display: flex; gap: 8px">
          <button type="button" class="btn btn--primary" @click="copyFlash">
            <Icon name="copy" :size="12" />
            Copy &amp; dismiss
          </button>
          <button type="button" class="btn btn--ghost" @click="closeTokenForm">Done</button>
        </div>
      </template>
      <template v-else>
        <div class="proj-config-grid">
          <div class="field">
            <label class="field__label" for="new-token-name">Token name</label>
            <input
              id="new-token-name"
              v-model="newTokenName"
              class="field__input"
              placeholder="e.g. CI sourcemap upload"
              autofocus
            />
          </div>
          <TokenAccessFields v-model:access="newTokenAccess" v-model:project-id="newTokenProject" :projects="projects" />
          <div class="field">
            <label class="field__label" for="new-token-expiry">Expires</label>
            <select id="new-token-expiry" v-model="newTokenExpiry" class="field__input">
              <option :value="90">In 90 days</option>
              <option :value="365">In 1 year</option>
              <option :value="0">Never</option>
            </select>
            <div class="field__hint">This cannot be changed later.</div>
          </div>
        </div>
        <div style="display: flex; gap: 8px; margin-top: 14px">
          <button
            type="submit"
            class="btn btn--primary"
            :disabled="!canCreate || creatingToken"
          >
            <Icon name="plus" :size="12" />
            {{ creatingToken ? 'Creating…' : 'Create token' }}
          </button>
          <button type="button" class="btn btn--ghost" @click="closeTokenForm">Cancel</button>
        </div>
      </template>
    </div>
  </form>

  <table class="token-table">
    <thead>
      <tr>
        <th>Name</th>
        <th v-if="projects.length > 1">Project</th>
        <th>Access</th>
        <th>Created</th>
        <th>Last used</th>
        <th>Expires</th>
        <th />
      </tr>
    </thead>
    <tbody>
      <tr v-for="t in tokens" :key="t.id">
        <td>{{ t.name }}</td>
        <td v-if="projects.length > 1" class="muted">{{ projectByID.get(t.project_id)?.name ?? '–' }}</td>
        <td class="muted">{{ TOKEN_ACCESS[tokenAccess(t)].label }}</td>
        <td class="muted">{{ formatDate(t.created_at) }}</td>
        <td class="muted">{{ t.last_used_at ? formatDate(t.last_used_at) : 'Never' }}</td>
        <td class="muted" :style="isExpired(t) ? 'color: var(--warning)' : ''">{{ isExpired(t) ? 'Expired ' : '' }}{{ t.expires_at ? formatDate(t.expires_at) : 'Never' }}</td>
        <td class="actions" style="position: relative; overflow: visible">
          <div v-if="canManageProjects" class="user-menu" @click.stop>
            <button
              class="user-menu__trigger"
              :class="{ 'user-menu__trigger--open': openMenuId === t.id }"
              aria-label="Token actions"
              aria-haspopup="true"
              :aria-expanded="openMenuId === t.id"
              @click="toggleUserMenu(t.id, $event)"
            >
              <Icon name="more-horizontal" :size="15" />
            </button>
            <div v-if="openMenuId === t.id" class="user-menu__dropdown">
              <button class="user-menu__item" @click="openEditToken(t)">
                <Icon name="pencil" :size="13" class="user-menu__item-icon" />
                Edit
              </button>
              <button class="user-menu__item user-menu__item--danger" @click="revoke(t.id, t.name)">
                <Icon name="trash-2" :size="13" class="user-menu__item-icon" />
                Revoke
              </button>
            </div>
          </div>
        </td>
      </tr>
      <tr v-if="tokens.length === 0">
        <td :colspan="projects.length > 1 ? 6 : 5" style="color: var(--text-3); text-align: center; padding: 24px">
          No tokens yet.
        </td>
      </tr>
    </tbody>
  </table>

  <!-- Edit token form -->
  <div v-if="editingToken" class="token-edit-panel">
    <form @submit="submitEditToken">
      <div class="token-edit-panel__title">Edit token</div>
      <div class="proj-config-grid" style="margin-top: 12px">
        <div class="field">
          <label class="field__label" for="edit-token-name">Token name</label>
          <input id="edit-token-name" v-model="editTokenName" class="field__input" type="text" placeholder="Token name" required />
        </div>
        <TokenAccessFields v-model:access="editTokenAccess" v-model:project-id="editTokenProject" :projects="projects" editing />
      </div>
      <div style="display: flex; gap: 8px; margin-top: 14px">
        <button type="submit" class="btn btn--primary" :disabled="updatingToken">
          {{ updatingToken ? 'Saving…' : 'Save changes' }}
        </button>
        <button type="button" class="btn btn--ghost" @click="closeEditToken">Cancel</button>
      </div>
    </form>
  </div>
</template>
