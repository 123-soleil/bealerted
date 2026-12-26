// What the views share. app.js fills it:
// - data: the last answer of ba-dashboard;
// - user: who is logged in, or nothing, and canEdit, which is false for who can only read;
// - page: what is opened, for fold;
// - get(name) and set(values): the filters, which are in the address;
// - refresh(): asks for the changes now.
export const app = {}

export const canEdit = () => app.canEdit !== false && !app.data.readOnly
export const canSilence = () => canEdit() && app.data.servers.some(s => s.canSilence)

// From the most serious one.
export const levelNames = { critical: 'Critical', high: 'High', medium: 'Medium', low: 'Low', none: 'No level' }
