<template>
  <router-link :to="`/items/${item.id}`" class="card">
    <div class="card-title">
      <span class="kind" :class="item.kind">{{ item.kind === 'issue' ? 'issue' : 'change' }}</span>
      {{ item.title }}
    </div>
    <div class="card-meta">
      <span v-if="item.category" class="cat">{{ item.category }}</span>
      <span v-for="r in item.repos" :key="r" class="repo">{{ r }}</span>
      <span class="age" :title="`in this stage since ${item.stage_since}`">{{ dur(item.stage_since) }}</span>
    </div>
    <div class="card-foot">
      <Chips :conditions="item.conditions" />
      <span v-if="item.open_feedback" class="chip info">{{ item.open_feedback }} feedback</span>
      <span v-if="item.pending_actions" class="chip warn">{{ item.pending_actions }} pending</span>
    </div>
  </router-link>
</template>

<script setup>
import Chips from './Chips.vue'
import { dur } from '../lib/format.js'

defineProps({ item: { type: Object, required: true } })
</script>
