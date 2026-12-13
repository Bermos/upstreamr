<template>
  <span class="chips">
    <span v-for="c in shown" :key="c.type" class="chip" :class="condTone[c.type] || 'muted'" :title="c.message || c.reason">
      {{ label(c) }}
    </span>
  </span>
</template>

<script setup>
import { computed } from 'vue'
import { condTone } from '../lib/format.js'

const props = defineProps({ conditions: { type: Object, default: () => ({}) }, all: Boolean })
const order = ['NeedsYou', 'Drifted', 'Conflicted', 'CIFailing', 'LinkSuggested', 'NeedsAgent', 'AwaitingReply', 'ForkApproved', 'Integrated', 'Deployed', 'UpstreamOpen', 'UpstreamMerged', 'UpstreamClosed', 'Linked']
const shown = computed(() =>
  order.map((t) => props.conditions?.[t]).filter((c) => c && c.status && (props.all || !['UpstreamOpen', 'UpstreamMerged', 'UpstreamClosed'].includes(c.type))),
)
function label(c) {
  const names = { NeedsYou: 'needs you', NeedsAgent: 'needs agent', CIFailing: 'CI failing', LinkSuggested: 'link?', ForkApproved: 'approved', AwaitingReply: 'awaiting reply', UpstreamOpen: 'upstream open', UpstreamMerged: 'merged upstream', UpstreamClosed: 'closed upstream' }
  return names[c.type] || c.type.toLowerCase()
}
</script>
