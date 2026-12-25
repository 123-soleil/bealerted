import { api, button, field, h } from './lib.js'

// startLogin shows a form each time that the server asks for a login. What the page showed is
// hidden until then. It calls again once the same person is back; for someone else, the page
// starts again. The path is the one of the API of the program.
export function startLogin(path, again) {
  let user, box
  addEventListener('login-needed', () => {
    document.body.classList.add('logged-out')
    if (box) return
    let done = false
    const input = props => h('input', { required: true, ...props })
    const name = input({ autocomplete: 'username', autocapitalize: 'none', spellcheck: 'false', value: user ?? '' })
    const password = input({ type: 'password', autocomplete: 'current-password' })
    const failure = h('p', { class: 'failure', role: 'alert' })
    const submit = h('button', { type: 'submit', class: 'button filled' }, 'Log in')
    const form = h('form', {
      class: 'form',
      onsubmit: async e => {
        e.preventDefault()
        submit.disabled = true
        failure.textContent = ''
        try {
          const answer = await api(path + 'login', {
            method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ user: name.value, password: password.value }),
          })
          if (user !== undefined && user !== answer.user) return location.reload()
          done = true
          box.close()
          box = undefined
          document.body.classList.remove('logged-out')
          again()
        } catch (e) {
          failure.textContent = e.message
          password.select()
        } finally {
          submit.disabled = false
        }
      },
    }, field('Name', name), field('Password', password), failure, h('div', { class: 'actions' }, submit))
    // Nothing else can be done on the page: the Escape key brings the form back.
    const open = h('dialog', { class: 'small', 'aria-labelledby': 'login-title', onclose: () => done ? open.remove() : open.showModal() },
      h('div', { class: 'dialog-title' }, h('h2', { id: 'login-title' }, 'Log in')), form)
    box = open
    document.body.append(box)
    box.showModal()
    ;(user ? password : name).focus()
  })

  // session tells who is logged in, and returns what the header shows of it.
  return session => {
    user = session.user
    return session.accounts ? [
      h('span', { class: 'user', title: session.canEdit ? 'Logged in' : 'Logged in, can only read' }, user),
      button('Log out', async () => {
        try { await api(path + 'logout', { method: 'POST' }) } finally { location.reload() }
      }, 'plain'),
    ] : []
  }
}
