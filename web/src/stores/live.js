import { defineStore } from 'pinia'

// Live updates over SSE. Views watch `tick` (any change) or `items[id]`.
export const useLive = defineStore('live', {
  state: () => ({ tick: 0, items: {}, connected: false, last: null }),
  actions: {
    connect() {
      if (this._es) return
      const es = new EventSource('/api/stream')
      this._es = es
      es.onopen = () => { this.connected = true }
      es.onerror = () => { this.connected = false }
      for (const topic of ['item', 'action', 'work', 'sync', 'approval', 'settings', 'build']) {
        es.addEventListener(topic, (ev) => {
          let data = {}
          try { data = JSON.parse(ev.data) } catch { /* ignore */ }
          this.last = { topic, ...data }
          if (topic === 'item' && data.id) this.items[data.id] = (this.items[data.id] || 0) + 1
          this.bump()
        })
      }
    },
    bump() {
      // coalesce bursts (a sync touches many items)
      clearTimeout(this._t)
      this._t = setTimeout(() => { this.tick++ }, 400)
    },
  },
})
