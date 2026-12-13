<template>
  <div class="login">
    <img src="/icon.svg" alt="" width="56" height="56" />
    <h1>upstreamr</h1>
    <p class="muted">Track changes and issues from fork to upstream.</p>
    <a class="btn primary" :href="loginURL">Sign in with GitHub</a>
    <button v-if="devLogin" class="btn" @click="dev">Local dev sign-in</button>
    <p v-if="error" class="error">{{ error }}</p>
  </div>
</template>

<script setup>
import { ref } from 'vue'
import { api } from '../lib/api.js'

const devLogin = ref(location.hostname === 'localhost' || location.hostname === '127.0.0.1')
const error = ref('')
const loginURL = '/auth/github/login?next=' + encodeURIComponent(location.pathname + location.search)
async function dev() {
  try {
    await api.post('/auth/dev-login')
    location.reload()
  } catch (e) {
    error.value = e.status === 404 ? 'Dev sign-in is only available in dev mode without GitHub OAuth.' : e.message
  }
}
</script>
