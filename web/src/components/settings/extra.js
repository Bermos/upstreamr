// Extra settings tabs: agents (tokens, delivery, inbox) and pauses.
import AgentSettings from './AgentSettings.vue'
import PauseSettings from './PauseSettings.vue'

export const extraSettingsTabs = [
  { id: 'agents', label: 'Agents & inbox', comp: AgentSettings },
  { id: 'pauses', label: 'Pauses', comp: PauseSettings },
]
