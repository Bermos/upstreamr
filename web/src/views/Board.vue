<template>
  <section>
    <div class="head">
      <h1>In flight</h1>
      <div class="row filters">
        <select v-model="kind">
          <option value="change">Changes</option>
          <option value="issue">Issues</option>
        </select>
        <select v-model="repo">
          <option value="">All repos</option>
          <option v-for="r in repos" :key="r" :value="r">{{ r }}</option>
        </select>
        <select v-model="category">
          <option value="">All categories</option>
          <option v-for="c in categories" :key="c" :value="c">{{ c }}</option>
        </select>
        <input v-model="q" type="search" placeholder="Search" />
        <label class="row"><input v-model.number="stale" type="number" min="0" style="width: 4em" /> days stale</label>
      </div>
    </div>
    <p v-if="error" class="error">{{ error }}</p>
    <div class="board">
      <div v-for="lane in lanes" :key="lane" class="lane">
        <h3>{{ stageLabels[lane] }} <span class="muted">{{ byLane[lane].length }}</span></h3>
        <ItemCard v-for="it in byLane[lane]" :key="it.id" :item="it" />
      </div>
    </div>
  </section>
</template>

<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { api } from '../lib/api.js'
import { changeLanes, issueLanes, stageLabels } from '../lib/format.js'
import { useLive } from '../stores/live.js'
import ItemCard from '../components/ItemCard.vue'

const live = useLive()
const items = ref([])
const kind = ref('change')
const repo = ref('')
const category = ref('')
const q = ref('')
const stale = ref(0)
const error = ref('')

const lanes = computed(() => (kind.value === 'change' ? changeLanes : issueLanes))
const repos = computed(() => [...new Set(items.value.flatMap((i) => i.repos))].sort())
const categories = computed(() => [...new Set(items.value.map((i) => i.category).filter(Boolean))].sort())
const filtered = computed(() =>
  items.value.filter((i) => {
    if (repo.value && !i.repos.includes(repo.value)) return false
    if (category.value && i.category !== category.value) return false
    if (q.value && !i.title.toLowerCase().includes(q.value.toLowerCase())) return false
    if (stale.value > 0 && Date.now() - new Date(i.stage_since).getTime() < stale.value * 86400000) return false
    return true
  }),
)
const byLane = computed(() => {
  const out = {}
  for (const l of lanes.value) out[l] = []
  for (const it of filtered.value) if (out[it.stage]) out[it.stage].push(it)
  return out
})

async function load() {
  try {
    items.value = await api.get(`/api/items?kind=${kind.value}`)
  } catch (e) {
    error.value = e.message
  }
}
onMounted(load)
watch(kind, load)
watch(() => live.tick, load)
</script>
