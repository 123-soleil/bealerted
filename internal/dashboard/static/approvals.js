import { approvalCards } from './approval.js'
import { api, toast } from './lib.js'
import { app, canEdit } from './state.js'

async function answer(one, approve) {
  try {
    await api('api/ba-dashboard/v1/approvals', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ server: one.server, id: one.id, approve }) })
    toast(`${one.title} is ${approve ? 'approved' : 'refused'}.`)
  } catch (e) {
    toast(e.message)
  }
  app.refresh()
}

// approvals shows the runs of ba-action that wait for someone, above the alerts.
export const approvals = () => approvalCards({ ...app.data.actions, canApprove: canEdit(), answer })
