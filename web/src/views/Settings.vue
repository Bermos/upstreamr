<template>
  <section>
    <h1>Settings</h1>
    <nav class="tabs">
      <button v-for="t in tabs" :key="t.id" :class="{ active: tab === t.id }" @click="tab = t.id">{{ t.label }}</button>
    </nav>
    <component :is="current" />
  </section>
</template>

<script setup>
import { computed, ref } from 'vue'
import GeneralSettings from '../components/settings/GeneralSettings.vue'
import RepoSettings from '../components/settings/RepoSettings.vue'
import IntegrationSettings from '../components/settings/IntegrationSettings.vue'
import ScheduleSettings from '../components/settings/ScheduleSettings.vue'
import RuleSettings from '../components/settings/RuleSettings.vue'
import { extraSettingsTabs } from '../components/settings/extra.js'

const base = [
  { id: 'general', label: 'GitHub & sync', comp: GeneralSettings },
  { id: 'repos', label: 'Repos', comp: RepoSettings },
  { id: 'integration', label: 'Integration', comp: IntegrationSettings },
  { id: 'schedule', label: 'Schedule', comp: ScheduleSettings },
  { id: 'rules', label: 'Categories & policies', comp: RuleSettings },
]
const tabs = computed(() => [...base, ...extraSettingsTabs])
const tab = ref(new URLSearchParams(location.search).get('tab') || 'general')
const current = computed(() => (tabs.value.find((t) => t.id === tab.value) || base[0]).comp)
</script>
