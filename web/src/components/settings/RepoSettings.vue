<template>
  <div class="stack">
    <section class="block">
      <h2>Watched repos</h2>
      <table class="table">
        <thead><tr><th>Repo</th><th>Role</th><th>Upstream</th><th>Last sync</th><th></th></tr></thead>
        <tbody>
          <tr v-for="r in repos" :key="r.id">
            <td><a :href="r.html_url" target="_blank" rel="noopener">{{ r.full_name }}</a></td>
            <td>{{ r.role }}</td>
            <td>{{ name(r.upstream_repo_id) }}</td>
            <td class="muted">{{ ago(r.last_synced_at) || 'never' }}</td>
            <td class="right"><button class="btn small danger" @click="remove(r)">Remove</button></td>
          </tr>
        </tbody>
      </table>
    </section>
    <section class="block">
      <h2>Add a repo</h2>
      <form class="row wrap" @submit.prevent="add">
        <input v-model="form.name" placeholder="owner/repo" required />
        <select v-model="form.role">
          <option value="fork">fork</option>
          <option value="upstream">upstream</option>
        </select>
        <input v-if="form.role === 'fork'" v-model="form.upstream" placeholder="upstream (optional, defaults to the GitHub parent)" class="grow" />
        <button class="btn primary">Add</button>
      </form>
      <p class="muted small">Upstreams are read with your GitHub account and only PRs and issues you opened are tracked there. Forks are tracked completely.</p>
      <p v-if="error" class="error">{{ error }}</p>
    </section>
  </div>
</template>

<script setup>
import { onMounted, ref } from 'vue'
import { api } from '../../lib/api.js'
import { ago } from '../../lib/format.js'

const repos = ref([])
const form = ref({ name: '', role: 'fork', upstream: '' })
const error = ref('')
const name = (id) => repos.value.find((r) => r.id === id)?.full_name || ''
async function load() {
  repos.value = await api.get('/api/repos')
}
async function add() {
  try {
    await api.post('/api/repos', form.value)
    form.value = { name: '', role: 'fork', upstream: '' }
    error.value = ''
    load()
  } catch (e) {
    error.value = e.message
  }
}
async function remove(r) {
  if (!confirm(`Stop watching ${r.full_name}? Its landings are removed from upstreamr.`)) return
  await api.del(`/api/repos/${r.id}`)
  load()
}
onMounted(load)
</script>
