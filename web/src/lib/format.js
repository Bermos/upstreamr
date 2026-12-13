export function ago(ts) {
  if (!ts || ts.startsWith('0001')) return ''
  const s = (Date.now() - new Date(ts).getTime()) / 1000
  if (s < 60) return 'just now'
  if (s < 3600) return `${Math.floor(s / 60)}m ago`
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`
  return `${Math.floor(s / 86400)}d ago`
}

export function dur(ts) {
  if (!ts || ts.startsWith('0001')) return ''
  const s = (Date.now() - new Date(ts).getTime()) / 1000
  if (s < 3600) return `${Math.max(1, Math.floor(s / 60))}m`
  if (s < 86400) return `${Math.floor(s / 3600)}h`
  return `${Math.floor(s / 86400)}d`
}

export function when(ts) {
  if (!ts || ts.startsWith('0001')) return ''
  return new Date(ts).toLocaleString()
}

export function short(sha) {
  return sha ? sha.slice(0, 8) : ''
}

export const stageLabels = {
  review: 'In review',
  integrated: 'Integrated',
  deployed: 'Deployed',
  upstream: 'Upstream open',
  merged: 'Merged upstream',
  dropped: 'Dropped',
  fork: 'Fork only',
  open: 'Upstream open',
  answered: 'Answered',
  closed: 'Closed',
}

export const changeLanes = ['review', 'integrated', 'deployed', 'upstream', 'merged']
export const issueLanes = ['fork', 'open', 'answered', 'closed']

// conditions worth showing as chips, with a tone
export const condTone = {
  NeedsYou: 'warn',
  NeedsAgent: 'info',
  Drifted: 'bad',
  Conflicted: 'bad',
  CIFailing: 'bad',
  LinkSuggested: 'warn',
  ForkApproved: 'good',
  Integrated: 'good',
  Deployed: 'good',
  UpstreamOpen: 'info',
  UpstreamMerged: 'good',
  UpstreamClosed: 'muted',
  AwaitingReply: 'warn',
  Linked: 'info',
  Dropped: 'muted',
}
