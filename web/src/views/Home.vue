<template>
  <section>
    <h1>Waiting for you</h1>
    <p class="muted">Status: {{ status }}</p>
  </section>
</template>

<script setup>
import { onMounted, ref } from 'vue'

const status = ref('loading')
onMounted(async () => {
  try {
    const res = await fetch('/healthz')
    status.value = res.ok ? 'ok' : `error ${res.status}`
  } catch (e) {
    status.value = String(e)
  }
})
</script>
