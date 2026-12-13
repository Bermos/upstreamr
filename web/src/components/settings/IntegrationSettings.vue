<template>
  <div class="stack">
    <section class="block">
      <h2>Integration targets</h2>
      <p class="muted small">A fork branch that production deploys from. upstreamr checks which changes it contains by patch-id, and flags drift. With "Rebuild from desired set" on, upstreamr derives the branch itself: it builds candidates on <code>&lt;branch&gt;-next</code>, and promotes one after fork CI is green and the promotion is approved.</p>
      <article v-for="t in targets" :key="t.id" class="target">
        <form class="grid2" @submit.prevent="save(t)">
          <label>Fork<select v-model="t.repo_id"><option v-for="r in forks" :key="r.id" :value="r.id">{{ r.full_name }}</option></select></label>
          <label>Branch<input v-model="t.branch" /></label>
          <label>Base<input v-model="t.base_ref" placeholder="upstream/main" /></label>
          <label>Environment<input v-model="t.environment" placeholder="prod" /></label>
          <label>Build mode<select v-model="t.build_mode"><option>merge</option><option>replay</option></select></label>
          <label class="row"><input v-model="t.reconcile" type="checkbox" /> Rebuild from desired set (L3)</label>
          <div class="row">
            <button class="btn primary small">Save</button>
            <button type="button" class="btn small danger" @click="remove(t)">Remove</button>
            <span class="muted small">head {{ (t.head_sha || '').slice(0, 8) }}</span>
          </div>
        </form>
        <IntegrationBuilds v-if="t.id && t.reconcile" :target="t" />
      </article>
      <button class="btn" :disabled="!forks.length" @click="targets.push({ repo_id: forks[0]?.id, branch: 'integration', base_ref: 'upstream/main', environment: 'prod', build_mode: 'merge', reconcile: false })">Add target</button>
      <p v-if="error" class="error">{{ error }}</p>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { api } from '../../lib/api.js'
import IntegrationBuilds from '../IntegrationBuilds.vue'

const targets = ref([])
const repos = ref([])
const error = ref('')
const forks = computed(() => repos.value.filter((r) => r.role === 'fork'))
async function load() {
  ;[targets.value, repos.value] = await Promise.all([api.get('/api/targets'), api.get('/api/repos')])
}
async function save(t) {
  try {
    await api.post('/api/targets', t)
    error.value = ''
    load()
  } catch (e) {
    error.value = e.message
  }
}
async function remove(t) {
  if (t.id) await api.del(`/api/targets/${t.id}`)
  load()
}
onMounted(load)
</script>
