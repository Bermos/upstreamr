<template>
  <section v-if="d" class="stack">
    <h1>Insights</h1>
    <div class="tiles">
      <div class="tile">
        <div class="tile-label">Carry stack</div>
        <div class="tile-value">{{ d.carry_stack }}</div>
        <div class="tile-sub muted">changes in integration, not merged upstream</div>
      </div>
      <div v-for="s in d.stages" :key="s.stage" class="tile">
        <div class="tile-label">{{ s.stage }}</div>
        <div class="tile-value">{{ s.count ? hours(s.median_hours) : '–' }}</div>
        <div class="tile-sub muted">median of {{ s.count }}<span v-if="s.count">, p90 {{ hours(s.p90_hours) }}</span></div>
      </div>
    </div>

    <section class="block">
      <h2>Carry stack by category</h2>
      <table v-if="d.carry_by_cat.length" class="table">
        <thead><tr><th>Category</th><th class="num">Changes</th></tr></thead>
        <tbody><tr v-for="c in d.carry_by_cat" :key="c.category"><td>{{ c.category }}</td><td class="num">{{ c.count }}</td></tr></tbody>
      </table>
      <p v-else class="muted">Nothing carried.</p>
    </section>

    <section class="block">
      <h2>Throughput by week</h2>
      <table v-if="d.weeks.length" class="table">
        <thead><tr><th>Week</th><th class="num">Integrated</th><th class="num">Deployed</th><th class="num">Merged upstream</th><th class="num">Dropped</th></tr></thead>
        <tbody>
          <tr v-for="w in d.weeks.slice().reverse()" :key="w.week">
            <td>{{ w.week }}</td><td class="num">{{ w.integrated }}</td><td class="num">{{ w.deployed }}</td><td class="num">{{ w.upstreamed }}</td><td class="num">{{ w.dropped }}</td>
          </tr>
        </tbody>
      </table>
      <p v-else class="muted">No activity in the last 12 weeks.</p>
    </section>

    <section class="block">
      <h2>Upstream first response</h2>
      <p class="muted small">Time from opening an upstream PR to the first review or comment from someone else.</p>
      <table v-if="d.review_latency.length" class="table">
        <thead><tr><th>Repo</th><th class="num">PRs</th><th class="num">Median first response</th><th class="num">Still waiting</th></tr></thead>
        <tbody>
          <tr v-for="r in d.review_latency" :key="r.repo">
            <td>{{ r.repo }}</td><td class="num">{{ r.prs }}</td><td class="num">{{ r.median_first_response_hours ? hours(r.median_first_response_hours) : '–' }}</td><td class="num">{{ r.waiting_for_first_response }}</td>
          </tr>
        </tbody>
      </table>
      <p v-else class="muted">No upstream PRs yet.</p>
    </section>

    <section class="block">
      <h2>Carry stack per integration build</h2>
      <table v-if="d.carry_history.length" class="table">
        <thead><tr><th>Build</th><th>When</th><th class="num">Changes included</th></tr></thead>
        <tbody>
          <tr v-for="p in d.carry_history.slice().reverse().slice(0, 30)" :key="p.seq + p.at"><td>#{{ p.seq }}</td><td>{{ when(p.at) }}</td><td class="num">{{ p.count }}</td></tr>
        </tbody>
      </table>
      <p v-else class="muted">Appears once a target rebuilds from its desired set.</p>
    </section>

    <section class="block">
      <h2>Actions</h2>
      <table v-if="Object.keys(d.action_outcomes).length" class="table">
        <thead><tr><th>Kind</th><th v-for="s in statuses" :key="s" class="num">{{ s }}</th></tr></thead>
        <tbody>
          <tr v-for="(row, kind) in d.action_outcomes" :key="kind"><td>{{ kind }}</td><td v-for="s in statuses" :key="s" class="num">{{ row[s] || 0 }}</td></tr>
        </tbody>
      </table>
      <p v-else class="muted">No actions yet.</p>
    </section>
  </section>
  <p v-else class="muted">Loading…</p>
</template>

<script setup>
import { onMounted, ref } from 'vue'
import { api } from '../lib/api.js'
import { when } from '../lib/format.js'

const d = ref(null)
const statuses = ['executed', 'pending', 'approved', 'rejected', 'failed', 'cancelled']
function hours(h) {
  if (h < 1) return `${Math.round(h * 60)}m`
  if (h < 48) return `${Math.round(h)}h`
  return `${Math.round(h / 24)}d`
}
onMounted(async () => {
  d.value = await api.get('/api/insights')
})
</script>

<style scoped>
.tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 0.6rem; }
.tile { background: var(--panel); border: 1px solid var(--line); border-radius: 12px; padding: 0.8rem 1rem; }
.tile-label { font-size: 0.8rem; color: var(--muted); }
.tile-value { font-size: 1.8rem; font-weight: 600; font-variant-numeric: tabular-nums; }
.tile-sub { font-size: 0.75rem; }
.num { text-align: right; font-variant-numeric: tabular-nums; }
</style>
