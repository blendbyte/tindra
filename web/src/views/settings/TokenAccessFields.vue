<script setup lang="ts">
import { computed, useId } from 'vue'
import type { Project } from '@/api/types'
import { TOKEN_ACCESS, type TokenAccess } from './shared'

// What a token may do, and the project it works in. The project stays in place but
// disabled for a token that creates projects, which belongs to none.
const props = defineProps<{ projects: Project[]; editing?: boolean }>()
const access = defineModel<TokenAccess>('access', { required: true })
const projectId = defineModel<string>('projectId', { required: true })

const id = useId()
const noProject = computed(() => access.value === 'create')
const shownProject = computed({
  get: () => (noProject.value ? '' : projectId.value),
  set: (v) => { projectId.value = v },
})

// An existing token cannot change between working in a project and creating them.
function unavailable(option: TokenAccess) {
  return !!props.editing && (option === 'create') !== noProject.value
}
</script>

<template>
  <div class="field" style="grid-column: 1 / -1" role="radiogroup" :aria-labelledby="`${id}-access`">
    <span :id="`${id}-access`" class="field__label">Access</span>
    <div class="radio-list">
      <label v-for="(option, key) in TOKEN_ACCESS" :key="key" class="radio-row" :class="{ 'radio-row--disabled': unavailable(key) }">
        <input v-model="access" type="radio" :name="`${id}-access`" :value="key" :disabled="unavailable(key)" />
        <span class="toggle-row__label">
          {{ option.label }}
          <span class="toggle-row__hint">{{ option.hint }}</span>
        </span>
      </label>
    </div>
    <div v-if="editing" class="field__hint">A token cannot switch between working in a project and creating projects. Create a new one instead.</div>
  </div>
  <div class="field">
    <label class="field__label" :for="`${id}-project`">Project</label>
    <select :id="`${id}-project`" v-model="shownProject" class="field__input" :disabled="noProject || projects.length === 0">
      <option v-if="noProject" value="">Not tied to a project</option>
      <option v-else-if="projects.length === 0" value="">No projects yet</option>
      <option v-for="p in projects" :key="p.id" :value="p.id">{{ p.name }}</option>
    </select>
  </div>
</template>
