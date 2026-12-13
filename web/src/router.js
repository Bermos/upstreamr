import { createRouter, createWebHistory } from 'vue-router'
import Waiting from './views/Waiting.vue'
import Board from './views/Board.vue'
import Done from './views/Done.vue'
import ItemDetail from './views/ItemDetail.vue'
import Settings from './views/Settings.vue'
import Connect from './views/Connect.vue'
import Insights from './views/Insights.vue'

export const routes = [
  { path: '/', name: 'waiting', component: Waiting, meta: { title: 'Waiting for you' } },
  { path: '/board', name: 'board', component: Board, meta: { title: 'In flight' } },
  { path: '/done', name: 'done', component: Done, meta: { title: 'Done' } },
  { path: '/items/:id', name: 'item', component: ItemDetail, props: true },
  { path: '/settings', name: 'settings', component: Settings, meta: { title: 'Settings' } },
  { path: '/insights', name: 'insights', component: Insights, meta: { title: 'Insights' } },
  { path: '/connect', name: 'connect', component: Connect, meta: { title: 'Connect agent' } },
]

export default createRouter({ history: createWebHistory(), routes })
