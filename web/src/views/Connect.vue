<template>
  <section class="connect">
    <div class="block">
      <h1>Connect {{ client ? client.name : 'an MCP client' }}</h1>
      <p v-if="error" class="error">{{ error }}</p>
      <template v-if="client">
        <p class="muted">
          <strong>{{ client.name }}</strong> ({{ client.redirect_hosts.join(', ') }}) wants to act as an upstreamr agent in this workspace.
          It can read items and queue actions; upstream actions still need your approval here.
        </p>
        <h2>Agent</h2>
        <div class="stack">
          <label v-for="a in agents" :key="a.id" class="row"><input v-model="choice" type="radio" :value="a.id" /> {{ a.name }} <span class="muted small">{{ a.client_kind }}</span></label>
          <label class="row"><input v-model="choice" type="radio" value="new" /> New agent</label>
          <div v-if="choice === 'new'" class="grid2">
            <label>Name<input v-model="newName" /></label>
            <label>Client
              <select v-model="newKind">
                <option value="claude-project">Claude Project</option>
                <option value="claude-code-cloud">Claude Code (cloud)</option>
                <option value="claude-code-local">Claude Code (local)</option>
                <option value="other">Other</option>
              </select>
            </label>
          </div>
        </div>
        <h2>Permissions</h2>
        <div class="stack">
          <label v-for="s in allScopes" :key="s" class="row"><input v-model="scopes" type="checkbox" :value="s" /> <code>{{ s }}</code> <span class="muted small">{{ scopeHelp[s] }}</span></label>
        </div>
        <div class="row" style="margin-top: 1rem">
          <button class="btn primary" :disabled="busy" @click="decide(false)">Allow</button>
          <button class="btn" :disabled="busy" @click="decide(true)">Deny</button>
        </div>
      </template>
    </div>
  </section>
</template>

<script setup>
import { onMounted, ref } from 'vue'
import { api } from '../lib/api.js'

const q = new URLSearchParams(location.search)
const client = ref(null)
const agents = ref([])
const choice = ref('new')
const newName = ref('')
const newKind = ref('claude-project')
const allScopes = ['items:read', 'items:write', 'actions:request', 'actions:green']
const scopeHelp = {
  'items:read': 'read items, dossiers and its inbox',
  'items:write': 'notes, links, splits, claims',
  'actions:request': 'queue upstream and integration actions for your approval',
  'actions:green': 'post fork comments without approval',
}
const requested = (q.get('scope') || '').split(' ').filter(Boolean)
const scopes = ref(requested.length ? requested : ['items:read', 'items:write', 'actions:request'])
const error = ref('')
const busy = ref(false)

onMounted(async () => {
  try {
    client.value = await api.get('/api/oauth/client?client_id=' + encodeURIComponent(q.get('client_id') || ''))
    agents.value = await api.get('/api/agents')
    newName.value = client.value.name
    if (agents.value.length === 1) choice.value = agents.value[0].id
  } catch (e) {
    error.value = e.status === 404 ? 'Unknown client. Start the connection again from your MCP client.' : e.message
  }
})

async function decide(deny) {
  busy.value = true
  error.value = ''
  const body = {
    client_id: q.get('client_id'),
    redirect_uri: q.get('redirect_uri'),
    code_challenge: q.get('code_challenge'),
    state: q.get('state') || '',
    resource: q.get('resource') || '',
    scopes: scopes.value,
    deny,
  }
  if (choice.value === 'new') body.new_agent = { name: newName.value, client_kind: newKind.value }
  else body.agent_id = choice.value
  try {
    const res = await api.post('/api/oauth/approve', body)
    location.href = res.redirect
  } catch (e) {
    error.value = e.message
    busy.value = false
  }
}
</script>

<style scoped>
.connect { max-width: 640px; margin: 2rem auto; }
</style>
