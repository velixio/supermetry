(function (defaults) {
  const script = document.currentScript
  const endpoint = new URL(script.src)
  const options = new URLSearchParams(endpoint.search)
  const text = key => options.get(key)?.trim() || defaults[key]
  endpoint.search = new URLSearchParams({ dsn: options.get('dsn'), eventId: options.get('eventId') })
  endpoint.hash = ''

  function open() {
    const previous = document.activeElement
    const host = document.body.appendChild(document.createElement('div'))
    const root = host.attachShadow({ mode: 'open' })
    function add(parent, tag, value) {
      const node = document.createElement(tag)
      if (value) node.textContent = value
      return parent.appendChild(node)
    }
    const style = add(root, 'style')
    style.nonce = script.nonce
    style.textContent = `
      dialog { color-scheme:light dark; background:Canvas; color:CanvasText; border:1px solid;
        font:1rem/1.5 system-ui,sans-serif; width:min(26rem,85vw); max-height:85dvh; overflow:auto;
        box-sizing:border-box; padding:1.25rem; border-radius:.75rem; overflow-wrap:anywhere }
      dialog::backdrop { background:rgb(0 0 0 / 55%) }
      h2 { margin:0; font-size:1.4em }
      label { display:block; margin-block:.75em }
      input, textarea, button { font:inherit; padding:.5em; border:1px solid; border-radius:.25em }
      input, textarea { display:block; width:100%; box-sizing:border-box; background:Canvas; color:CanvasText }
      textarea { resize:vertical }
      button { cursor:pointer; background:CanvasText; color:Canvas; max-width:100%; margin-block:.25em }
      button[aria-disabled] { cursor:wait; border-style:dashed }
      :focus-visible { outline:3px solid CanvasText; outline-offset:3px }
    `
    const dialog = add(root, 'dialog')
    dialog.lang = defaults.lang
    dialog.dir = defaults.lang === 'ar' ? 'rtl' : 'ltr'
    add(dialog, 'h2', text('title')).id = 'title'
    dialog.setAttribute('aria-labelledby', 'title')
    const form = add(dialog, 'form')
    add(form, 'p', text('subtitle')).id = 'description'
    dialog.setAttribute('aria-describedby', 'description')
    if (text('subtitle2')) add(form, 'p', text('subtitle2'))

    function field(label, type, key) {
      const input = add(add(form, 'label', text(label)), 'input')
      input.type = type
      input.autocomplete = key
      input.value = options.get(key) || ''
      return input
    }
    const name = field('labelName', 'text', 'name')
    const email = field('labelEmail', 'email', 'email')
    email.maxLength = 254
    const comments = add(add(form, 'label', text('labelComments')), 'textarea')
    comments.rows = 4
    comments.required = true
    // The server keeps 5000 bytes, and most scripts need more than one byte for a letter.
    // What was just inserted ends at the caret: shorten that and keep the text behind it.
    comments.maxLength = 5000
    const limit = () => {
      const caret = comments.selectionEnd
      const bytes = value => new TextEncoder().encode(value)
      const after = comments.value.slice(caret)
      const before = bytes(comments.value.slice(0, caret))
      let room = Math.max(0, 5000 - bytes(after).length)
      if (before.length <= room) return
      while (room && (before[room] & 0xC0) === 0x80) room-- // never cut inside a letter
      const kept = new TextDecoder('utf-8', { ignoreBOM: true }).decode(before.slice(0, room))
      comments.value = kept + after
      comments.setSelectionRange(kept.length, kept.length)
    }
    const error = add(form, 'div')
    error.setAttribute('role', 'alert')
    const submit = add(form, 'button', text('labelSubmit'))
    const status = add(dialog, 'div')
    status.setAttribute('role', 'status')
    const close = add(dialog, 'button', text('labelClose'))
    close.addEventListener('click', () => dialog.close())
    dialog.addEventListener('close', () => {
      host.remove()
      previous?.focus()
      window.postMessage('__sentry_reportdialog_closed__', location.origin)
    })
    comments.addEventListener('invalid', () => comments.setCustomValidity(text('errorFormEntry')))
    comments.addEventListener('input', event => {
      comments.setCustomValidity('')
      if (!event.isComposing) limit()
    })
    comments.addEventListener('compositionend', limit) // its last input event still counts as composing
    form.addEventListener('submit', async event => {
      event.preventDefault()
      if (!comments.value.trim()) {
        comments.setCustomValidity(text('errorFormEntry'))
        comments.reportValidity()
        return
      }
      if (submit.hasAttribute('aria-disabled')) return
      submit.setAttribute('aria-disabled', 'true')
      for (const input of [name, email, comments]) input.readOnly = true
      error.textContent = ''
      try {
        const response = await fetch(endpoint, {
          method: 'POST', credentials: 'omit', redirect: 'error', referrerPolicy: 'strict-origin',
          body: new URLSearchParams({ comments: comments.value, email: email.value }),
        })
        if (!response.ok) throw new Error()
        if (!dialog.open) return
        dialog.removeAttribute('aria-describedby')
        form.remove()
        status.textContent = text('successMessage')
        close.focus()
      } catch {
        submit.removeAttribute('aria-disabled')
        for (const input of [name, email, comments]) input.readOnly = false
        error.textContent = text('errorGeneric')
        if (dialog.open) submit.focus()
      }
    })
    dialog.showModal()
    name.focus()
  }

  if (document.body) open()
  else document.addEventListener('DOMContentLoaded', open, { once: true })
})(DIALOG_MESSAGES)
