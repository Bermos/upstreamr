<template>
  <div v-if="s" class="stack">
    <section class="block">
      <h2>Categories</h2>
      <p class="muted small">Regular expressions on titles. The category may use capture groups like <code>$2 plugin</code>. Without a match the conventional-commit scope is used.</p>
      <div v-for="(c, i) in s.categories" :key="i" class="row">
        <input v-model="c.match" class="grow" placeholder="^(fix|feat)\((gitlab|github)\)" />
        <input v-model="c.category" placeholder="$2 plugin" />
        <button class="btn small" @click="s.categories.splice(i, 1)">✕</button>
      </div>
      <button class="btn small" @click="(s.categories ||= []).push({ match: '', category: '' })">Add rule</button>
    </section>
    <section class="block">
      <h2>Policies</h2>
      <label class="row"><input v-model="s.policies.amber_auto_approve" type="checkbox" /> Auto-approve amber integration actions</label>
      <label class="row"><input v-model="s.policies.require_fork_approval" type="checkbox" /> … only when the fork PR is approved</label>
      <label class="row"><input v-model="s.policies.require_green_ci" type="checkbox" /> … only when CI is green</label>
      <label class="row">Approvals expire after <input v-model.number="s.policies.approval_ttl_hours" type="number" min="1" style="width: 5em" /> hours</label>
    </section>
    <button class="btn primary" @click="save">Save</button>
    <p v-if="msg" class="muted">{{ msg }}</p>
  </div>
</template>

<script setup>
import { onMounted, ref } from 'vue'
import { api } from '../../lib/api.js'

const s = ref(null)
const msg = ref('')
onMounted(async () => {
  s.value = (await api.get('/api/settings')).settings
  s.value.categories ||= []
})
async function save() {
  try {
    await api.put('/api/settings', s.value)
    msg.value = 'Saved.'
  } catch (e) {
    msg.value = e.message
  }
}
</script>
