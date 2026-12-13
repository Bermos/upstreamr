<template>
  <div v-if="s" class="stack">
    <section class="block">
      <h2>Inbox check schedule</h2>
      <p class="muted small">Pull clients (Claude Projects, other agents) check their inbox on this schedule. Outside working hours only urgent work is handed out.</p>
      <form class="grid2" @submit.prevent="save">
        <label>Time zone<input v-model="s.schedule.time_zone" placeholder="Europe/Zurich" /></label>
        <label>Working hours
          <span class="row"><input v-model.number="s.schedule.work_start_hour" type="number" min="0" max="23" /> to <input v-model.number="s.schedule.work_end_hour" type="number" min="1" max="24" /></span>
        </label>
        <label>Working days
          <span class="row wrap">
            <label v-for="(d, i) in days" :key="d" class="row"><input v-model="s.schedule.work_days" type="checkbox" :value="i" />{{ d }}</label>
          </span>
        </label>
        <label>Every N minutes in working hours<input v-model.number="s.schedule.work_interval_minutes" type="number" min="5" /></label>
        <label>Every N minutes otherwise<input v-model.number="s.schedule.off_interval_minutes" type="number" min="15" /></label>
        <label>Debounce (seconds)<input v-model.number="s.debounce_seconds" type="number" min="0" /></label>
        <div><button class="btn primary">Save</button></div>
      </form>
      <h3>Cron expressions for your agents' scheduled tasks</h3>
      <ul><li v-for="c in crons" :key="c.cron"><code>{{ c.cron }}</code> <span class="muted">{{ c.label }} ({{ s.schedule.time_zone }})</span></li></ul>
      <p v-if="msg" class="muted">{{ msg }}</p>
    </section>
  </div>
</template>

<script setup>
import { onMounted, ref } from 'vue'
import { api } from '../../lib/api.js'

const days = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
const s = ref(null)
const crons = ref([])
const msg = ref('')
async function load() {
  const res = await api.get('/api/settings')
  s.value = res.settings
  crons.value = res.crons
}
async function save() {
  try {
    const res = await api.put('/api/settings', s.value)
    crons.value = res.crons
    msg.value = 'Saved. Agents get a schedule_changed work item and re-sync on their next check.'
  } catch (e) {
    msg.value = e.message
  }
}
onMounted(load)
</script>
