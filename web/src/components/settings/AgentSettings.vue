<template>
  <div class="stack">
    <section class="block">
      <div class="row between">
        <h2>Agents</h2>
        <button class="btn" @click="edit({})">Add agent</button>
      </div>
      <p class="muted small">
        An agent is a Claude Project, a Claude Code setup or any other MCP client. Work for an item goes to the agent that claimed it, then its owner, then the default agent.
        MCP endpoint: <code>{{ mcpURL }}</code>
      </p>
      <table v-if="agents.length" class="table">
        <thead><tr><th>Name</th><th>Client</th><th>Delivery</th><th>Queued</th><th>Last seen</th><th></th></tr></thead>
        <tbody>
          <tr v-for="a in agents" :key="a.id">
            <td>{{ a.name }} <span v-if="a.id === defaultID" class="chip info">default</span></td>
            <td>{{ kinds[a.client_kind] || a.client_kind }}</td>
            <td>{{ deliveries[a.delivery] || a.delivery }}<span v-if="a.delivery === 'routine' && !a.has_routine_token" class="chip warn">no token</span></td>
            <td>{{ a.queued }}</td>
            <td class="muted">{{ ago(a.last_seen_at) || 'never' }}</td>
            <td class="row">
              <button class="btn small" @click="edit(a)">Edit</button>
              <button class="btn small" @click="openTokens(a)">Tokens</button>
              <button class="btn small danger" @click="remove(a)">Delete</button>
            </td>
          </tr>
        </tbody>
      </table>
      <p v-else class="muted">No agents yet. Connect a Claude Project as a remote MCP connector ({{ mcpURL }}); the sign-in creates the agent. Or add one here and create a token.</p>
    </section>

    <section v-if="form" class="block">
      <h2>{{ form.id ? 'Edit agent' : 'New agent' }}</h2>
      <form class="grid2" @submit.prevent="save">
        <label>Name<input v-model="form.name" required /></label>
        <label>Client
          <select v-model="form.client_kind">
            <option v-for="(l, k) in kinds" :key="k" :value="k">{{ l }}</option>
          </select>
        </label>
        <label>Delivery
          <select v-model="form.delivery">
            <option v-for="(l, k) in deliveries" :key="k" :value="k">{{ l }}</option>
          </select>
        </label>
        <template v-if="form.delivery === 'routine'">
          <label>Routine trigger id<input v-model="form.routine_id" placeholder="trig_..." /></label>
          <label>Routine API token<input v-model="form.routine_token" type="password" :placeholder="form.has_routine_token ? 'stored; leave empty to keep' : 'sk-ant-oat01-...'" autocomplete="off" /></label>
        </template>
        <label class="row"><input v-model="form.default" type="checkbox" /> Default agent</label>
        <div class="row"><button class="btn primary">Save</button><button type="button" class="btn" @click="form = null">Cancel</button></div>
      </form>
      <p class="muted small">{{ help[form.delivery] }}</p>
      <p v-if="msg" class="error">{{ msg }}</p>
    </section>

    <section v-if="tokAgent" class="block">
      <div class="row between">
        <h2>Tokens for {{ tokAgent.name }}</h2>
        <button class="btn small" @click="tokAgent = null">Close</button>
      </div>
      <div v-if="newToken" class="banner">
        Copy this token now, it is shown only once: <code>{{ newToken }}</code>
      </div>
      <form class="row wrap" @submit.prevent="createToken">
        <input v-model="tokName" placeholder="token name" />
        <label v-for="s in scopes" :key="s" class="row small"><input v-model="tokScopes" type="checkbox" :value="s" />{{ s }}</label>
        <button class="btn">Create token</button>
      </form>
      <table class="table">
        <tbody>
          <tr v-for="t in tokens" :key="t.id">
            <td>{{ t.name || t.kind }} <span class="chip">{{ t.kind }}</span></td>
            <td class="small">{{ t.scopes.join(', ') }}</td>
            <td class="muted small">used {{ ago(t.last_used_at) || 'never' }}</td>
            <td><span v-if="!t.revoked_at.startsWith('0001')" class="chip bad">revoked</span><button v-else class="btn small danger" @click="revoke(t)">Revoke</button></td>
          </tr>
        </tbody>
      </table>
    </section>

    <section class="block">
      <h2>Inbox</h2>
      <p class="muted small">Queued and claimed work items. Push agents get these automatically; Dispatch pushes one now.</p>
      <table v-if="work.length" class="table">
        <tbody>
          <tr v-for="w in work" :key="w.id">
            <td><router-link v-if="w.item_id" :to="'/items/' + w.item_id">{{ w.reason }}</router-link><span v-else>{{ w.reason }}</span> <span v-if="w.urgent" class="chip warn">urgent</span></td>
            <td class="small">{{ agentName(w.agent_id) }}</td>
            <td class="small"><span class="chip">{{ w.status }}</span> <span v-if="w.delivered_via" class="muted">via {{ w.delivered_via }} {{ ago(w.delivered_at) }}</span> <a v-if="w.session_url" :href="w.session_url" target="_blank" rel="noopener">session</a></td>
            <td class="small muted">{{ readyLabel(w) }}</td>
            <td class="row">
              <button class="btn small" @click="dispatch(w)">Dispatch</button>
              <button class="btn small" @click="done(w)">Done</button>
            </td>
          </tr>
        </tbody>
      </table>
      <p v-else class="muted">Inbox is empty.</p>
      <p v-if="workMsg" class="muted small">{{ workMsg }}</p>
    </section>
  </div>
</template>

<script setup>
import { onMounted, ref, computed, watch } from 'vue'
import { api } from '../../lib/api.js'
import { ago } from '../../lib/format.js'
import { useLive } from '../../stores/live.js'

const kinds = { 'claude-project': 'Claude Project', 'claude-code-cloud': 'Claude Code (cloud)', 'claude-code-local': 'Claude Code (local)', other: 'Other MCP client' }
const deliveries = { none: 'Pull (scheduled checks)', routine: 'Routine fire', channel: 'Channel', 'fork-comment': 'Fork comment' }
const help = {
  none: 'The agent checks its inbox with next_work_items on the schedule (Settings → Schedule). Claude Projects use scheduled tasks for this.',
  routine: 'upstreamr fires a Claude Code routine with only the work item ids. Create a routine with an API trigger and paste its id and token. Fires are coalesced to at most one every 5 minutes.',
  channel: 'Run `upstreamr channel` as an MCP server in Claude Code (with UPSTREAMR_URL and UPSTREAMR_TOKEN). Work items arrive in the running session.',
  'fork-comment': 'upstreamr comments on the item’s existing fork PR or issue, so a session subscribed to it wakes up.',
}
const scopes = ['items:read', 'items:write', 'actions:request', 'actions:green']

const agents = ref([])
const defaultID = ref('')
const form = ref(null)
const msg = ref('')
const tokAgent = ref(null)
const tokens = ref([])
const tokName = ref('')
const tokScopes = ref(['items:read', 'items:write', 'actions:request'])
const newToken = ref('')
const work = ref([])
const workMsg = ref('')
const mcpURL = computed(() => (agents.value[0] && agents.value[0].mcp_url) || location.origin + '/mcp')

async function load() {
  agents.value = await api.get('/api/agents')
  const s = await api.get('/api/settings')
  defaultID.value = s.settings.default_agent_id || ''
  work.value = await api.get('/api/work')
}
function agentName(id) {
  const a = agents.value.find((x) => x.id === id)
  return a ? a.name : id
}
function readyLabel(w) {
  const t = new Date(w.ready_at).getTime()
  if (t > Date.now()) return `ready in ${Math.ceil((t - Date.now()) / 60000)}m`
  return 'ready'
}
function edit(a) {
  msg.value = ''
  form.value = { id: a.id, name: a.name || '', client_kind: a.client_kind || 'claude-project', delivery: a.delivery || 'none', routine_id: a.routine_id || '', routine_token: '', has_routine_token: a.has_routine_token, default: a.id ? a.id === defaultID.value : agents.value.length === 0 }
}
async function save() {
  const f = form.value
  const body = { name: f.name, client_kind: f.client_kind, delivery: f.delivery, routine_id: f.routine_id, default: f.default }
  if (f.routine_token) body.routine_token = f.routine_token
  try {
    if (f.id) await api.put('/api/agents/' + f.id, body)
    else await api.post('/api/agents', body)
    form.value = null
    await load()
  } catch (e) {
    msg.value = e.message
  }
}
async function remove(a) {
  if (!confirm(`Delete agent ${a.name} and revoke its tokens?`)) return
  await api.del('/api/agents/' + a.id)
  await load()
}
async function openTokens(a) {
  tokAgent.value = a
  newToken.value = ''
  tokens.value = await api.get(`/api/agents/${a.id}/tokens`)
}
async function createToken() {
  const res = await api.post(`/api/agents/${tokAgent.value.id}/tokens`, { name: tokName.value, scopes: tokScopes.value })
  newToken.value = res.token
  tokName.value = ''
  tokens.value = await api.get(`/api/agents/${tokAgent.value.id}/tokens`)
}
async function revoke(t) {
  await api.del('/api/tokens/' + t.id)
  tokens.value = await api.get(`/api/agents/${tokAgent.value.id}/tokens`)
}
async function dispatch(w) {
  try {
    await api.post(`/api/work/${w.id}/dispatch`)
    workMsg.value = 'Dispatched.'
  } catch (e) {
    workMsg.value = e.message
  }
  work.value = await api.get('/api/work')
}
async function done(w) {
  await api.post(`/api/work/${w.id}/done`)
  work.value = await api.get('/api/work')
}

const live = useLive()
watch(() => live.tick, () => {
  if (live.last && (live.last.topic === 'work' || live.last.topic === 'settings')) load()
})
onMounted(load)
</script>
