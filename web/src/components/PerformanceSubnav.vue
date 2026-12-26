<script setup lang="ts">
import { onUnmounted, ref } from 'vue'
import { useInvestigationStore } from '@/stores/investigation'
import { investigationQuery } from '@/router/investigation'
const investigation = useInvestigationStore()
import { useRoute } from 'vue-router'
import { vActiveInView } from '@/directives/activeInView'
const route = useRoute()

// On phones the tabs need the whole row, so a page's own filters join the
// others behind the Filters button, as on Issues and Logs.
const phone = window.matchMedia('(max-width: 640px)')
const inFilters = ref(phone.matches)
const onResize = () => { inFilters.value = phone.matches }
phone.addEventListener('change', onResize)
onUnmounted(() => phone.removeEventListener('change', onResize))
</script>

<template>
  <div class="perf-subnav">
    <nav v-active-in-view="'.perf-subnav__link--active'" class="perf-subnav__tabs" aria-label="Performance views">
    <RouterLink
      :to="{ path: '/performance/transactions', query: investigationQuery(investigation) }"
      class="perf-subnav__link"
      :class="{ 'perf-subnav__link--active': route.path === '/performance/transactions' || route.path === '/transactions' }"
    >Transactions</RouterLink>
    <RouterLink
      :to="{ path: '/performance/queries', query: investigationQuery(investigation) }"
      class="perf-subnav__link"
      :class="{ 'perf-subnav__link--active': route.path === '/performance/queries' }"
    >Queries</RouterLink>
    <RouterLink
      :to="{ path: '/performance/caches', query: investigationQuery(investigation) }"
      class="perf-subnav__link"
      :class="{ 'perf-subnav__link--active': route.path === '/performance/caches' }"
    >Caches</RouterLink>
    <RouterLink
      :to="{ path: '/performance/jobs', query: investigationQuery(investigation) }"
      class="perf-subnav__link"
      :class="{ 'perf-subnav__link--active': route.path === '/performance/jobs' }"
    >Jobs</RouterLink>
    <RouterLink
      :to="{ path: '/performance/browser', query: investigationQuery(investigation) }"
      class="perf-subnav__link"
      :class="{ 'perf-subnav__link--active': route.path === '/performance/browser' }"
    >Browser</RouterLink>
    </nav>
    <Teleport v-if="$slots.actions" defer to="#page-filters" :disabled="!inFilters">
      <div class="perf-subnav__actions"><slot name="actions" /></div>
    </Teleport>
  </div>
</template>
