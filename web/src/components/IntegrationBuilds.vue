<template>
  <div class="stack">
    <h3>Desired set <span class="muted small">(applied in this order onto {{ target.base_ref }})</span></h3>
    <ol v-if="desired.length" class="desired">
      <li v-for="(id, i) in desired" :key="id" class="row">
        <router-link :to="'/items/' + id">{{ title(id) }}</router-link>
        <span v-if="conflicted(id)" class="chip bad">conflict</span>
        <span class="grow"></span>
        <button class="btn small" :disabled="i === 0" @click="move(i, -1)">↑</button>
        <button class="btn small" :disabled="i === desired.length - 1" @click="move(i, 1)">↓</button>
        <button class="btn small danger" @click="drop(i)">Remove</button>
      </li>
    </ol>
    <p v-else class="muted small">Empty. Add changes below, or let agents request integration.include.</p>
    <div class="row wrap">
      <select v-model="pick">
        <option value="">Add a change…</option>
        <option v-for="c in candidates" :key="c.id" :value="c.id">{{ c.title }}</option>
      </select>
      <button class="btn small" :disabled="!pick" @click="add">Add</button>
      <button class="btn small" :disabled="!dirty" @click="saveDesired">Save order</button>
      <button class="btn small" @click="rebuild">Rebuild now</button>
    </div>
    <p v-if="msg" class="muted small">{{ msg }}</p>

    <h3>Builds</h3>
    <table v-if="builds.length" class="table">
      <tbody>
        <tr v-for="b in builds" :key="b.id">
          <td>#{{ b.seq }} <span class="chip" :class="statusClass(b.status)">{{ b.status }}</span> <span v-if="b.result_sha === target.head_sha" class="chip info">live</span></td>
          <td class="small"><code>{{ (b.result_sha || '').slice(0, 8) }}</code> on <code>{{ b.base_sha.slice(0, 8) }}</code></td>
          <td class="small">{{ b.included.length }} included<span v-if="b.skipped.length">, {{ b.skipped.length }} skipped</span></td>
          <td class="small muted">{{ ago(b.created_at) }}</td>
          <td class="row">
            <button class="btn small" @click="toggle(b)">{{ open === b.id ? 'Hide' : 'Details' }}</button>
            <button v-if="b.result_sha && b.result_sha !== target.head_sha && b.status !== 'failed'" class="btn small primary" @click="promote(b)">{{ b.status === 'candidate' ? 'Promote' : 'Roll back to this' }}</button>
          </td>
        </tr>
      </tbody>
    </table>
    <p v-else class="muted small">No builds yet. upstreamr builds when the desired set, a change or the base moves.</p>
    <div v-if="detail" class="block">
      <h4>Build #{{ detail.seq }}</h4>
      <p v-for="s in detail.skipped" :key="s.change_id" class="small">Skipped <router-link :to="'/items/' + s.change_id">{{ title(s.change_id) }}</router-link>: {{ s.reason }}</p>
      <p class="small">
        <button class="btn small" @click="compare(detail)">Compare with {{ target.branch }}</button>
        <span v-if="cmp && cmp.identical" class="chip good">same tree as {{ target.branch }}</span>
      </p>
      <pre v-if="cmp && cmp.diff" class="diff">{{ cmp.diff }}</pre>
      <pre class="log small">{{ detail.log }}</pre>
    </div>
  </div>
</template>

<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { api } from '../lib/api.js'
import { ago } from '../lib/format.js'
import { useLive } from '../stores/live.js'

const props = defineProps({ target: { type: Object, required: true } })
const builds = ref([])
const titles = ref({})
const items = ref([])
const desired = ref([])
const version = ref(0)
const dirty = ref(false)
const pick = ref('')
const msg = ref('')
const open = ref('')
const cmp = ref(null)

const detail = computed(() => builds.value.find((b) => b.id === open.value))
const candidates = computed(() => items.value.filter((i) => !desired.value.includes(i.id)))

function title(id) {
  const it = items.value.find((i) => i.id === id)
  return (it && it.title) || titles.value[id] || id
}
function conflicted(id) {
  const it = items.value.find((i) => i.id === id)
  return it && it.conditions && it.conditions.Conflicted && it.conditions.Conflicted.status
}
function statusClass(s) {
  return { promoted: 'good', candidate: 'info', failed: 'bad' }[s] || ''
}
async function load() {
  const res = await api.get(`/api/targets/${props.target.id}/builds`)
  builds.value = res.builds
  titles.value = res.titles
  if (!dirty.value) {
    desired.value = [...(res.target.desired_set || [])]
    version.value = res.target.desired_version
  }
  items.value = await api.get('/api/items?kind=change&limit=500')
}
function move(i, d) {
  const a = desired.value
  ;[a[i], a[i + d]] = [a[i + d], a[i]]
  dirty.value = true
}
function drop(i) {
  desired.value.splice(i, 1)
  dirty.value = true
}
function add() {
  desired.value.push(pick.value)
  pick.value = ''
  dirty.value = true
}
async function saveDesired() {
  try {
    const t = await api.put(`/api/targets/${props.target.id}/desired`, { set: desired.value, version: version.value })
    version.value = t.desired_version
    dirty.value = false
    msg.value = 'Saved. A new build starts shortly.'
  } catch (e) {
    msg.value = e.status === 409 ? 'Someone else changed the desired set. Reloaded it.' : e.message
    dirty.value = false
    load()
  }
}
async function rebuild() {
  try {
    await api.post(`/api/targets/${props.target.id}/build`)
    msg.value = 'Built.'
    load()
  } catch (e) {
    msg.value = e.message
  }
}
function toggle(b) {
  open.value = open.value === b.id ? '' : b.id
  cmp.value = null
}
async function compare(b) {
  cmp.value = await api.get(`/api/builds/${b.id}/compare`)
}
async function promote(b) {
  if (!confirm(`Move ${props.target.branch} to build #${b.seq}? The current tip is tagged so you can roll back.`)) return
  try {
    await api.post(`/api/builds/${b.id}/promote`)
    msg.value = `${props.target.branch} now points at build #${b.seq}.`
  } catch (e) {
    msg.value = e.message
  }
  load()
}
const live = useLive()
watch(() => live.tick, () => {
  if (live.last && (live.last.topic === 'build' || live.last.topic === 'settings')) load()
})
onMounted(load)
</script>

<style scoped>
.desired { padding-left: 1.2rem; margin: 0; }
.desired li { padding: 0.15rem 0; }
.grow { flex: 1; }
.log, .diff { white-space: pre-wrap; max-height: 300px; overflow: auto; background: var(--muted-bg); padding: 0.5rem; border-radius: 6px; }
</style>
