<template>
  <div v-if="me" class="stack">
    <section class="block">
      <h2>GitHub</h2>
      <p v-if="!me.github_configured" class="note warn">
        GitHub OAuth is not configured on this instance. Register an OAuth App with callback
        <code>{{ me.public_url }}/auth/github/callback</code> and set <code>github.client_id</code> and
        <code>UPSTREAMR_GITHUB_CLIENT_SECRET</code>. See docs/setup.md.
      </p>
      <p v-else-if="me.github_connected">
        Connected as <strong>{{ me.user.login }}</strong> with scopes <code>{{ me.github_scopes || 'unknown' }}</code>.
        <a class="btn small" href="/auth/github/login?next=/settings">Reconnect</a>
      </p>
      <p v-else>
        <a class="btn primary" href="/auth/github/login?next=/settings">Connect GitHub</a>
      </p>
      <p class="muted small">
        Fork webhooks: {{ me.webhooks ? `on, deliver to ${me.public_url}/hooks/github` : 'off (polling only); set UPSTREAMR_GITHUB_WEBHOOK_SECRET to enable' }}
      </p>
    </section>
    <section class="block">
      <h2>Sync</h2>
      <p>
        Last run {{ ago(me.sync.last_run) || 'never' }}<span v-if="me.sync.last_duration"> in {{ me.sync.last_duration }}</span>.
        <span v-if="me.sync.running">Running now.</span>
        <span v-if="me.sync.rate_remaining >= 0" class="muted"> GitHub API calls left: {{ me.sync.rate_remaining }}</span>
      </p>
      <p v-if="me.sync.last_error" class="error">{{ me.sync.last_error }}</p>
      <button class="btn" @click="sync">Sync now</button>
      <a class="btn" href="/api/settings/export">Export config as YAML</a>
    </section>
    <section class="block">
      <h2>Account</h2>
      <p class="muted">Workspace {{ me.workspace.name }} · role {{ me.role }} · version {{ me.version }}</p>
      <button class="btn" @click="logout">Sign out</button>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted } from 'vue'
import { api } from '../../lib/api.js'
import { ago } from '../../lib/format.js'
import { useSession } from '../../stores/session.js'

const session = useSession()
const me = computed(() => session.me)
onMounted(() => session.load())
async function sync() {
  await api.post('/api/sync')
  setTimeout(() => session.load(), 1500)
}
async function logout() {
  await session.logout()
  location.href = '/'
}
</script>
