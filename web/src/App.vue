<template>
  <div v-if="!session.loaded" class="center muted">Loading…</div>
  <Login v-else-if="!session.me" />
  <template v-else>
    <header class="topbar">
      <router-link to="/" class="brand">
        <img src="/icon.svg" alt="" width="22" height="22" /> upstreamr
      </router-link>
      <nav class="nav">
        <router-link v-for="n in nav" :key="n.to" :to="n.to" class="navlink" :exact-active-class="n.to === '/' ? 'active' : ''" :active-class="n.to === '/' ? '' : 'active'">
          {{ n.label }}<span v-if="n.badge" class="badge">{{ n.badge }}</span>
        </router-link>
      </nav>
      <span class="live" :class="{ on: live.connected }" :title="live.connected ? 'Live updates on' : 'Reconnecting…'"></span>
    </header>
    <div v-if="banner" class="banner">{{ banner }}</div>
    <main class="content">
      <router-view />
    </main>
  </template>
</template>

<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { useSession } from './stores/session.js'
import { useLive } from './stores/live.js'
import { api } from './lib/api.js'
import Login from './views/Login.vue'

const session = useSession()
const live = useLive()
const waiting = ref(0)

const nav = computed(() => [
  { to: '/', label: 'Waiting', badge: waiting.value || null },
  { to: '/board', label: 'In flight' },
  { to: '/done', label: 'Done' },
  { to: '/insights', label: 'Insights' },
  { to: '/settings', label: 'Settings' },
])

const banner = computed(() => {
  const me = session.me
  if (!me) return ''
  if (!me.github_connected && me.github_configured) return 'Connect GitHub in Settings so upstreamr can sync.'
  if (me.sync && me.sync.last_error) return `Last sync failed: ${me.sync.last_error}`
  return ''
})

async function refreshCount() {
  try {
    const ov = await api.get('/api/overview')
    waiting.value = ov.actions.length + ov.human_feedback.length + ov.problems.length
  } catch { /* signed out */ }
}

onMounted(async () => {
  await session.load()
  if (session.me) {
    live.connect()
    refreshCount()
  }
})
watch(() => live.tick, () => { refreshCount(); if (live.last?.topic === 'sync') session.load() })
</script>
