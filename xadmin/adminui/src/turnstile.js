function loadTurnstile() {
  if (window.turnstile) return Promise.resolve(window.turnstile)

  return new Promise((resolve, reject) => {
    const script = document.createElement('script')
    const fail = () => {
      clearTimeout(timer)
      script.remove()
      reject(new Error('人机验证加载失败，请重试'))
    }
    const timer = setTimeout(fail, 15000)
    script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit'
    script.onload = () => {
      clearTimeout(timer)
      if (window.turnstile) resolve(window.turnstile)
      else fail()
    }
    script.onerror = fail
    document.head.appendChild(script)
  })
}

// 发码和登录各发起一次验证，避免复用已消费的令牌。
export async function turnstileToken(form, sitekey, action) {
  if (!form) throw new Error('请返回登录页重试')
  if (form.querySelector('.login-turnstile')) throw new Error('请先完成当前人机验证')

  const container = document.createElement('div')
  container.className = 'login-turnstile'
  form.insertBefore(container, form.querySelector('.login-button'))
  let api, widget, timer
  try {
    api = await loadTurnstile()
    return await new Promise((resolve, reject) => {
      const fail = () => reject(new Error('人机验证失败或已超时，请重试'))
      timer = setTimeout(fail, 120000)
      widget = api.render(container, {
        sitekey,
        action,
        callback: resolve,
        'error-callback': fail,
        'expired-callback': fail,
        'timeout-callback': fail
      })
    })
  } finally {
    clearTimeout(timer)
    if (widget != null) api.remove(widget)
    container.remove()
  }
}
