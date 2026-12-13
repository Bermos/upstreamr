<template>
  <section v-if="d" class="detail">
    <div class="head">
      <div>
        <div class="muted small">
          <span class="kind" :class="d.item.kind">{{ d.item.kind }}</span>
          {{ stageLabels[d.item.stage] || d.item.stage }} since {{ when(d.item.stage_since) }}
          <span v-if="d.item.category"> · {{ d.item.category }}</span>
          <span v-if="d.item.archived"> · archived</span>
        </div>
        <h1 v-if="!editing" @dblclick="editing = true">{{ d.item.title }}</h1>
        <form v-else class="row" @submit.prevent="saveTitle">
          <input v-model="title" class="grow" />
          <button class="btn small">Save</button>
        </form>
        <Chips :conditions="d.item.conditions" all />
      </div>
      <div class="row">
        <button class="btn small" @click="archive(!d.item.archived)">{{ d.item.archived ? 'Unarchive' : 'Archive' }}</button>
      </div>
    </div>

    <div v-if="d.suggested_link" class="note warn">
      This looks like the same change as
      <router-link :to="`/items/${d.suggested_link.item_id}`">{{ d.suggested_link.title }}</router-link>
      ({{ d.item.conditions.LinkSuggested?.message }}).
      <button class="btn small primary" @click="suggestion(true)">Link them</button>
      <button class="btn small" @click="suggestion(false)">Not the same</button>
    </div>
    <div v-for="c in problems" :key="c.type" class="note bad">{{ c.type }}: {{ c.message || c.reason }}</div>

    <div class="cols">
      <div>
        <section class="block">
          <h2>Landings</h2>
          <table class="table">
            <tbody>
              <tr v-for="l in d.landings" :key="l.id">
                <td><span class="side" :class="l.side">{{ l.side }}</span></td>
                <td>
                  <a :href="l.url" target="_blank" rel="noopener">{{ l.repo }}#{{ l.number }}</a>
                  <div class="muted small">{{ l.title }}</div>
                  <div v-if="!l.confirmed" class="small warn-text">unconfirmed link: {{ l.link_evidence }}</div>
                </td>
                <td>
                  <span class="state" :class="l.state">{{ l.state }}</span>
                  <div v-if="l.kind === 'pr'" class="muted small">
                    review {{ l.review_state || 'n/a' }} · CI {{ l.ci_state || 'n/a' }}<br />
                    {{ l.head_ref }} @ {{ short(l.head_sha) }}
                  </div>
                </td>
                <td class="right">
                  <button v-if="!l.confirmed" class="btn small" @click="move(l.id, d.item.id)">Confirm</button>
                  <button v-if="d.landings.length > 1" class="btn small" @click="split(l.id)">Split off</button>
                </td>
              </tr>
            </tbody>
          </table>
          <form class="row" @submit.prevent="attach">
            <input v-model="attachRef" class="grow" placeholder="Attach PR/issue: URL or owner/repo#123" />
            <button class="btn small">Attach</button>
          </form>
        </section>

        <section class="block">
          <h2>Feedback <span class="muted">{{ openFeedback }} open</span></h2>
          <p v-if="!d.feedback.length" class="muted">No feedback yet.</p>
          <article v-for="f in d.feedback" :key="f.id" class="feedback" :class="f.state">
            <div class="row between">
              <span><strong>{{ f.author }}</strong> · {{ f.source_kind }}<span v-if="f.path"> · {{ f.path }}:{{ f.line }}</span> · {{ ago(f.created_at) }}</span>
              <span class="state">{{ f.state }}</span>
            </div>
            <blockquote>{{ f.body }}</blockquote>
            <div class="row">
              <a :href="f.url" target="_blank" rel="noopener" class="small">open</a>
              <button v-for="s in fbStates(f)" :key="s" class="btn small" @click="setFB(f.id, s)">{{ s.replace('_', ' ') }}</button>
            </div>
          </article>
        </section>

        <section v-if="d.item.kind === 'change'" class="block">
          <h2>Revisions</h2>
          <p v-if="!d.revisions?.length" class="muted">No revision computed yet (needs a git fetch of the PR head).</p>
          <ol class="revs">
            <li v-for="r in d.revisions" :key="r.id">
              rev {{ r.seq }} · {{ short(r.head_sha) }} · {{ r.commit_shas.length }} commit(s)
              <span v-if="r.rebase_of" class="muted">· rebase, same content</span>
              <span v-else-if="r.seq > 1" class="warn-text">· content changed</span>
              · {{ ago(r.created_at) }}
            </li>
          </ol>
          <div v-if="d.integration?.integrated" class="muted small">
            Integration: {{ d.integration.integrated.found }} of {{ d.integration.integrated.total }} commits in {{ d.integration.integrated.ref }}
            <span v-if="d.integration.deployed"> · deployed: {{ d.integration.deployed.found }}/{{ d.integration.deployed.total }}</span>
          </div>
          <div class="row">
            <button class="btn small" @click="showDiff('diff')">Diff</button>
            <button v-if="d.revisions?.length > 1" class="btn small" @click="showDiff('range-diff')">Range-diff vs previous</button>
          </div>
          <pre v-if="diff" class="diff">{{ diff }}</pre>
        </section>
      </div>

      <div>
        <section class="block">
          <h2>Intent and decisions</h2>
          <p v-if="d.item.intent">{{ d.item.intent }}</p>
          <ul class="notes">
            <li v-for="n in d.notes" :key="n.id">
              <span class="tag">{{ n.kind }}</span> {{ n.body }}
              <div class="muted small">{{ n.author }} · {{ ago(n.created_at) }}</div>
            </li>
          </ul>
          <form class="stack" @submit.prevent="addNote">
            <textarea v-model="noteBody" rows="2" placeholder="Add a note or decision"></textarea>
            <div class="row">
              <select v-model="noteKind">
                <option value="note">note</option>
                <option value="decision">decision</option>
                <option value="intent">intent</option>
              </select>
              <button class="btn small">Add</button>
            </div>
          </form>
        </section>

        <section class="block">
          <h2>Linked items</h2>
          <ul>
            <li v-for="l in d.links" :key="l.item_id + l.kind">
              {{ l.direction === 'out' ? l.kind : `${l.kind} (from)` }}
              <router-link :to="`/items/${l.item_id}`">{{ l.title }}</router-link>
              <span class="muted small"> · {{ l.stage }}</span>
            </li>
          </ul>
          <form class="row" @submit.prevent="linkItem">
            <select v-model="linkKind">
              <option value="fixes">fixes</option>
              <option value="related">related</option>
              <option value="superseded_by">superseded by</option>
            </select>
            <input v-model="linkTo" class="grow" placeholder="item id" />
            <button class="btn small">Link</button>
          </form>
        </section>

        <section v-if="d.actions.length" class="block">
          <h2>Actions</h2>
          <ul>
            <li v-for="a in d.actions" :key="a.id">
              <span class="tier" :class="a.tier">{{ a.tier }}</span> {{ a.kind }} · {{ a.status }}
              <a v-if="a.result_url" :href="a.result_url" target="_blank" rel="noopener">result</a>
              <span v-if="a.note" class="muted"> · {{ a.note }}</span>
              <span v-if="a.error" class="error"> · {{ a.error }}</span>
            </li>
          </ul>
        </section>

        <section v-if="d.lease || d.work?.length" class="block">
          <h2>Agents</h2>
          <p v-if="d.lease" class="small">Claimed by agent {{ d.lease.agent_id }} until {{ when(d.lease.expires_at) }}</p>
        </section>

        <section class="block">
          <h2>Timeline</h2>
          <ul class="timeline">
            <li v-for="e in d.timeline" :key="e.seq">
              <span class="muted">{{ when(e.received_at) }}</span> {{ e.type }}
              <span class="muted small">{{ eventDetail(e) }}</span>
            </li>
          </ul>
        </section>
      </div>
    </div>
    <p v-if="error" class="error">{{ error }}</p>
  </section>
  <p v-else-if="error" class="error">{{ error }}</p>
  <p v-else class="muted">Loading…</p>
</template>

<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { api } from '../lib/api.js'
import { ago, short, stageLabels, when } from '../lib/format.js'
import { useLive } from '../stores/live.js'
import Chips from '../components/Chips.vue'

const props = defineProps({ id: { type: String, required: true } })
const router = useRouter()
const live = useLive()
const d = ref(null)
const error = ref('')
const editing = ref(false)
const title = ref('')
const noteBody = ref('')
const noteKind = ref('note')
const linkTo = ref('')
const linkKind = ref('fixes')
const attachRef = ref('')
const diff = ref('')

const openFeedback = computed(() => d.value.feedback.filter((f) => f.state === 'open' || f.state === 'needs_human').length)
const problems = computed(() => ['Drifted', 'Conflicted'].map((t) => d.value.item.conditions[t]).filter((c) => c && c.status))

async function load() {
  try {
    d.value = await api.get(`/api/items/${props.id}`)
    title.value = d.value.item.title
    error.value = ''
  } catch (e) {
    error.value = e.message
  }
}
async function act(fn) {
  try {
    await fn()
    await load()
  } catch (e) {
    error.value = e.message
  }
}
const saveTitle = () => act(async () => { await api.patch(`/api/items/${props.id}`, { title: title.value }); editing.value = false })
const archive = (v) => act(() => api.patch(`/api/items/${props.id}`, { archived: v }))
const addNote = () => act(async () => { await api.post(`/api/items/${props.id}/notes`, { kind: noteKind.value, body: noteBody.value }); noteBody.value = '' })
const linkItem = () => act(async () => { await api.post(`/api/items/${props.id}/links`, { to: linkTo.value, kind: linkKind.value }); linkTo.value = '' })
const setFB = (id, state) => act(() => api.post(`/api/feedback/${id}`, { state }))
const move = (landing, item) => act(() => api.post(`/api/landings/${landing}/move`, { item_id: item }))
const attach = () => act(async () => {
  const res = await api.post('/api/items', { landings: [attachRef.value], kind: d.value.item.kind, title: d.value.item.title, existing: props.id })
  if (res?.warnings?.length) error.value = res.warnings.join('; ')
  attachRef.value = ''
})
async function split(landing) {
  try {
    const it = await api.post(`/api/landings/${landing}/split`)
    router.push(`/items/${it.id}`)
  } catch (e) {
    error.value = e.message
  }
}
async function suggestion(accept) {
  try {
    const res = await api.post(`/api/items/${props.id}/suggestion`, { accept })
    if (accept) router.push(`/items/${res.item_id}`)
    else load()
  } catch (e) {
    error.value = e.message
  }
}
async function showDiff(kind) {
  try {
    diff.value = await api.get(`/api/items/${props.id}/${kind}`)
  } catch (e) {
    diff.value = e.message
  }
}
function fbStates(f) {
  return ['addressed', 'wontfix', 'needs_human', 'open'].filter((s) => s !== f.state)
}
function eventDetail(e) {
  try {
    const p = typeof e.payload === 'string' ? JSON.parse(atob(e.payload)) : e.payload
    if (!p) return ''
    return p.by || p.author || p.kind || p.to || ''
  } catch {
    return ''
  }
}
onMounted(load)
watch(() => props.id, () => { diff.value = ''; load() })
watch(() => live.items[props.id], load)
</script>
