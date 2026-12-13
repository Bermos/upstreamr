<template>
  <div class="stack">
    <section class="block">
      <h2>Away</h2>
      <p class="muted small">During a pause work still queues, but no agent is woken and checks return nothing (unless you allow a daily digest). Approvals don't expire while you're away.</p>
      <div class="row wrap">
        <button class="btn" @click="quick(untilMonday())">Away until Monday</button>
        <button class="btn" @click="quick(days(7))">Away for a week</button>
        <button class="btn" @click="quick(days(14))">Away for two weeks</button>
      </div>
    </section>

    <section class="block">
      <h2>{{ form.id ? 'Edit pause' : 'New pause' }}</h2>
      <form class="grid2" @submit.prevent="save">
        <label>From<input v-model="form.start" type="datetime-local" /></label>
        <label>Until<input v-model="form.end" type="datetime-local" required /></label>
        <label>Note<input v-model="form.note" placeholder="Vacation" /></label>
        <label class="row"><input v-model="form.daily_digest" type="checkbox" /> Daily digest for agents</label>
        <label class="row"><input v-model="form.agents_keep_going" type="checkbox" /> Agents keep going on green actions</label>
        <label class="row"><input v-model="form.away_notice" type="checkbox" /> Away notice to upstream reviewers</label>
      </form>
      <div v-if="form.away_notice" class="stack">
        <label class="small muted">Reply posted once per upstream PR or issue when a maintainer comments during the pause. <code>{until}</code> becomes the return date. Saving approves exactly this text.
          <textarea v-model="form.away_template" rows="3" style="width: 100%"></textarea>
        </label>
        <p class="small">Preview: <em>{{ preview }}</em></p>
      </div>
      <div class="row">
        <button class="btn primary" @click="save">{{ form.id ? 'Save' : 'Start pause' }}</button>
        <button v-if="form.id" class="btn" @click="reset">Cancel</button>
      </div>
      <p v-if="msg" class="error">{{ msg }}</p>
    </section>

    <section class="block">
      <h2>Pauses</h2>
      <table v-if="pauses.length" class="table">
        <tbody>
          <tr v-for="p in pauses" :key="p.id">
            <td>{{ when(p.start) }} → {{ when(p.end) }} <span v-if="active(p)" class="chip warn">active</span><span v-else-if="past(p)" class="chip">past</span></td>
            <td>{{ p.note }}</td>
            <td class="small"><span v-if="p.daily_digest" class="chip">digest</span> <span v-if="p.agents_keep_going" class="chip">agents keep going</span> <span v-if="p.away_notice" class="chip info">away notice</span></td>
            <td class="row"><button class="btn small" @click="edit(p)">Edit</button><button class="btn small danger" @click="remove(p)">{{ active(p) ? 'End now' : 'Delete' }}</button></td>
          </tr>
        </tbody>
      </table>
      <p v-else class="muted">No pauses.</p>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { api } from '../../lib/api.js'
import { when } from '../../lib/format.js'

const pauses = ref([])
const defaultTemplate = ref('')
const msg = ref('')
const form = ref(blank())

function blank() {
  return { id: '', start: '', end: '', note: '', daily_digest: false, agents_keep_going: false, away_notice: false, away_template: defaultTemplate.value }
}
function local(d) {
  const z = new Date(d.getTime() - d.getTimezoneOffset() * 60000)
  return z.toISOString().slice(0, 16)
}
function days(n) {
  const d = new Date()
  d.setDate(d.getDate() + n)
  d.setHours(8, 0, 0, 0)
  return d
}
function untilMonday() {
  const d = new Date()
  const add = ((8 - d.getDay()) % 7) || 7
  d.setDate(d.getDate() + add)
  d.setHours(8, 0, 0, 0)
  return d
}
const preview = computed(() => {
  const end = form.value.end ? new Date(form.value.end) : new Date()
  return (form.value.away_template || '').replaceAll('{until}', end.toLocaleDateString(undefined, { weekday: 'short', day: 'numeric', month: 'short' }))
})
const active = (p) => new Date(p.start) <= new Date() && new Date(p.end) > new Date()
const past = (p) => new Date(p.end) <= new Date()

async function load() {
  const res = await api.get('/api/pauses')
  pauses.value = res.pauses.slice().sort((a, b) => b.start.localeCompare(a.start))
  defaultTemplate.value = res.default_away_template
  if (!form.value.id && !form.value.away_template) form.value.away_template = defaultTemplate.value
}
function reset() {
  form.value = blank()
  msg.value = ''
}
function edit(p) {
  form.value = { ...p, start: local(new Date(p.start)), end: local(new Date(p.end)), away_template: p.away_template || defaultTemplate.value }
}
async function quick(end) {
  form.value = { ...blank(), start: local(new Date()), end: local(end) }
  await save()
}
async function save() {
  msg.value = ''
  const f = form.value
  if (!f.end) {
    msg.value = 'Pick an end date.'
    return
  }
  const body = { ...f, start: f.start ? new Date(f.start).toISOString() : undefined, end: new Date(f.end).toISOString() }
  try {
    if (f.id) await api.put('/api/pauses/' + f.id, body)
    else await api.post('/api/pauses', body)
    reset()
    await load()
  } catch (e) {
    msg.value = e.message
  }
}
async function remove(p) {
  // ending an active pause keeps it on record (approval expiry uses it)
  if (active(p)) await api.put('/api/pauses/' + p.id, { ...p, end: new Date().toISOString() })
  else await api.del('/api/pauses/' + p.id)
  await load()
}
onMounted(load)
</script>
