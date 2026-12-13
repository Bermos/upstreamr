import { defineStore } from 'pinia'
import { api } from '../lib/api.js'

export const useSession = defineStore('session', {
  state: () => ({ me: null, loaded: false, error: null }),
  actions: {
    async load() {
      try {
        this.me = await api.get('/api/me')
        this.error = null
      } catch (e) {
        this.me = null
        this.error = e.status === 401 ? null : e.message
      } finally {
        this.loaded = true
      }
    },
    async logout() {
      await api.post('/auth/logout')
      this.me = null
    },
  },
})
