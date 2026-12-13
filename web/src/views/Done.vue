<template>
  <section>
    <div class="head">
      <h1>Done</h1>
      <select v-model.number="days">
        <option :value="7">Last 7 days</option>
        <option :value="30">Last 30 days</option>
        <option :value="90">Last 90 days</option>
      </select>
    </div>
    <div v-for="w in weeks" :key="w.label" class="block">
      <h2>{{ w.label }}</h2>
      <div v-for="g in w.groups" :key="g.stage" class="group">
        <h3>{{ stageLabels[g.stage] }} <span class="muted">{{ g.items.length }}</span></h3>
        <div class="grid">
          <ItemCard v-for="it in g.items" :key="it.id" :item="it" />
        </div>
      </div>
    </div>
    <p v-if="!weeks.length" class="muted">Nothing finished in this period yet.</p>
  </section>
</template>

<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { api } from '../lib/api.js'
import { stageLabels } from '../lib/format.js'
import { useLive } from '../stores/live.js'
import ItemCard from '../components/ItemCard.vue'

const live = useLive()
const days = ref(30)
const items = ref([])
const doneStages = ['integrated', 'deployed', 'merged', 'dropped', 'closed']

function weekStart(d) {
  const x = new Date(d)
  x.setHours(0, 0, 0, 0)
  x.setDate(x.getDate() - ((x.getDay() + 6) % 7))
  return x
}
const weeks = computed(() => {
  const map = new Map()
  for (const it of items.value) {
    if (!doneStages.includes(it.stage)) continue
    const ws = weekStart(it.stage_since).toISOString().slice(0, 10)
    if (!map.has(ws)) map.set(ws, {})
    const g = map.get(ws)
    ;(g[it.stage] ||= []).push(it)
  }
  return [...map.entries()]
    .sort((a, b) => b[0].localeCompare(a[0]))
    .map(([k, g]) => ({ label: `Week of ${k}`, groups: doneStages.filter((s) => g[s]).map((s) => ({ stage: s, items: g[s] })) }))
})
async function load() {
  items.value = await api.get(`/api/items?archived=all&since_days=${days.value}`)
}
onMounted(load)
watch(days, load)
watch(() => live.tick, load)
</script>
