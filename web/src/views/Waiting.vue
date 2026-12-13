<template>
  <section>
    <div class="head">
      <h1>Waiting for you</h1>
      <button class="btn small" :disabled="syncing" @click="sync">{{ syncing ? 'Syncing…' : 'Sync now' }}</button>
    </div>
    <p v-if="ov && ov.pause" class="note">
      Paused until {{ when(ov.pause.end) }}<span v-if="ov.pause.note">: {{ ov.pause.note }}</span>. Agents' inbox checks return nothing until then.
    </p>
    <p v-if="error" class="error">{{ error }}</p>
    <div v-if="!ov" class="muted">Loading…</div>
    <template v-else>
      <div v-if="empty" class="empty">
        <p>Nothing waits for you. 🎉</p>
        <p class="muted">{{ counts }}</p>
      </div>

      <section v-if="ov.actions.length" class="block">
        <div class="head">
          <h2>{{ ov.actions.length }} outward action{{ ov.actions.length === 1 ? '' : 's' }} on {{ itemCount }} item{{ itemCount === 1 ? '' : 's' }}</h2>
          <div class="row">
            <button class="btn primary" :disabled="!selected.length || busy" @click="decide('approve')">Approve {{ selected.length }}</button>
            <button class="btn" :disabled="!selected.length || busy" @click="rejecting = !rejecting">Reject…</button>
          </div>
        </div>
        <div v-if="rejecting" class="reject">
          <textarea v-model="note" rows="2" placeholder="Note for the agent (becomes feedback on the item)"></textarea>
          <button class="btn danger" :disabled="busy" @click="decide('reject')">Reject {{ selected.length }}</button>
        </div>
        <label class="row selall"><input type="checkbox" :checked="allSelected" @change="toggleAll" /> Select all</label>
        <article v-for="a in ov.actions" :key="a.id" class="action" :class="a.tier">
          <label class="row">
            <input v-model="selected" type="checkbox" :value="a.id" />
            <span class="tier" :class="a.tier">{{ a.tier }}</span>
            <strong>{{ kindLabel(a.kind) }}</strong>
            <router-link :to="`/items/${a.item_id}`" class="muted">{{ a.item_title }}</router-link>
          </label>
          <ActionPreview :action="a" />
          <div class="muted small">requested by {{ a.requested_by }} · {{ ago(a.created_at) }} · hash {{ a.content_hash.slice(0, 12) }}</div>
        </article>
      </section>

      <section v-if="ov.human_feedback.length" class="block">
        <h2>Questions for you</h2>
        <article v-for="f in ov.human_feedback" :key="f.id" class="feedback">
          <div><router-link :to="`/items/${f.item_id}`">{{ f.item_title }}</router-link> · {{ f.author }} · <a :href="f.url" target="_blank" rel="noopener">open</a></div>
          <blockquote>{{ f.body }}</blockquote>
          <div class="row">
            <button class="btn small" @click="setFB(f.id, 'addressed')">Answered</button>
            <button class="btn small" @click="setFB(f.id, 'open')">Hand back to agent</button>
          </div>
        </article>
      </section>

      <section v-if="ov.problems.length" class="block">
        <h2>Problems</h2>
        <div class="grid">
          <ItemCard v-for="it in ov.problems" :key="it.id" :item="it" />
        </div>
      </section>

      <section class="block">
        <h2>Recent activity</h2>
        <ul class="timeline">
          <li v-for="e in ov.recent" :key="e.seq">
            <span class="muted">{{ ago(e.received_at) }}</span>
            <router-link v-if="e.item_id" :to="`/items/${e.item_id}`">{{ e.type }}</router-link>
            <span v-else>{{ e.type }}</span>
          </li>
        </ul>
      </section>
    </template>
  </section>
</template>

<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { api } from '../lib/api.js'
import { ago, when } from '../lib/format.js'
import { useLive } from '../stores/live.js'
import ItemCard from '../components/ItemCard.vue'
import ActionPreview from '../components/ActionPreview.vue'

const live = useLive()
const ov = ref(null)
const error = ref('')
const selected = ref([])
const busy = ref(false)
const syncing = ref(false)
const rejecting = ref(false)
const note = ref('')

const empty = computed(() => ov.value && !ov.value.actions.length && !ov.value.human_feedback.length && !ov.value.problems.length)
const itemCount = computed(() => new Set((ov.value?.actions || []).map((a) => a.item_id)).size)
const allSelected = computed(() => ov.value && ov.value.actions.length && selected.value.length === ov.value.actions.length)
const counts = computed(() => {
  const c = ov.value?.counts?.change || {}
  const n = Object.values(c).reduce((a, b) => a + b, 0)
  return `${n} change${n === 1 ? '' : 's'} tracked.`
})

function kindLabel(k) {
  return {
    'upstream.open_pr': 'Open upstream PR',
    'upstream.open_issue': 'Open upstream issue',
    'upstream.comment': 'Comment upstream',
    'upstream.reply_review': 'Reply to review',
    'upstream.update': 'Edit upstream PR/issue',
    'upstream.close': 'Close upstream PR/issue',
    'upstream.away_reply': 'Away notice',
    'integration.include': 'Include in integration',
    'integration.exclude': 'Exclude from integration',
    'integration.promote': 'Promote integration build',
    'item.drop': 'Drop item',
  }[k] || k
}

async function load() {
  try {
    ov.value = await api.get('/api/overview')
    const ids = new Set(ov.value.actions.map((a) => a.id))
    selected.value = selected.value.filter((id) => ids.has(id))
    error.value = ''
  } catch (e) {
    error.value = e.message
  }
}
function toggleAll() {
  selected.value = allSelected.value ? [] : ov.value.actions.map((a) => a.id)
}
async function decide(decision) {
  busy.value = true
  try {
    await api.post('/api/approvals', { action_ids: selected.value, decision, note: note.value })
    selected.value = []
    note.value = ''
    rejecting.value = false
    await load()
  } catch (e) {
    error.value = e.message
  } finally {
    busy.value = false
  }
}
async function setFB(id, state) {
  await api.post(`/api/feedback/${id}`, { state })
  load()
}
async function sync() {
  syncing.value = true
  try {
    await api.post('/api/sync')
  } catch (e) {
    error.value = e.message
  }
  setTimeout(() => { syncing.value = false }, 3000)
}
onMounted(load)
watch(() => live.tick, load)
</script>
