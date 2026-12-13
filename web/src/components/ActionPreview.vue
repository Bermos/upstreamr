<template>
  <div class="preview">
    <div v-if="p.repo" class="muted small">
      {{ p.repo }}<span v-if="p.number">#{{ p.number }}</span>
      <span v-if="p.head"> · head {{ p.head }}<span v-if="p.head_sha"> @ {{ p.head_sha.slice(0, 8) }}</span></span>
      <span v-if="p.base"> → {{ p.base }}</span>
    </div>
    <div v-if="p.title" class="ptitle">{{ p.title }}</div>
    <pre v-if="p.body" class="pbody">{{ p.body }}</pre>
    <div v-if="p.state" class="muted small">set state: {{ p.state }}</div>
    <div v-if="p.change_ids" class="muted small">{{ p.change_ids.length }} change(s)</div>
  </div>
</template>

<script setup>
import { computed } from 'vue'

const props = defineProps({ action: { type: Object, required: true } })
const p = computed(() => {
  if (props.action.preview) return props.action.preview
  try {
    const raw = props.action.payload
    return typeof raw === 'string' ? JSON.parse(atob(raw)) : raw || {}
  } catch {
    return {}
  }
})
</script>
