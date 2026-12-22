import { turnstileToken } from './turnstile'

function loginForm() {
  return document.querySelector('#login #form')
}

function usernameInput(form) {
  return form?.querySelector('input[placeholder="用户名"]')
}

function emailCodeInput(form) {
  return form?.querySelector('.input-email-code')
}

function http() {
  return window.App.config.globalProperties.$http
}

let statusRequest

function loadStatus() {
  if (!statusRequest) {
    statusRequest = http().get('/user/email/code/status', { cacheEnable: false })
      .then(resp => resp.data)
      .catch(err => {
        statusRequest = null
        throw err
      })
  }
  return statusRequest
}

function message(text, type = 'info') {
  if (window.ElMessage) {
    window.ElMessage({ message: text, type })
    return
  }
  const form = loginForm()
  if (!form) return
  let tips = form.querySelector('.email-code-tips')
  if (!tips) {
    tips = document.createElement('div')
    tips.className = 'email-code-tips'
    form.appendChild(tips)
  }
  tips.textContent = text
}

function startCountdown(button, seconds = 60) {
  let remain = seconds
  button.disabled = true
  button.textContent = `${remain}s`
  const timer = window.setInterval(() => {
    remain -= 1
    button.textContent = remain > 0 ? `${remain}s` : '发送验证码'
    if (remain <= 0) {
      button.disabled = false
      window.clearInterval(timer)
    }
  }, 1000)
}

async function sendEmailCode(button) {
  const form = loginForm()
  const username = usernameInput(form)?.value.trim()
  if (!username) {
    message('请先输入用户名', 'error')
    return
  }

  button.disabled = true
  button.textContent = '发送中'
  try {
    await http().post('/user/email/code', { username })
    message('验证码已发送', 'success')
    startCountdown(button)
  } catch {
    button.disabled = false
    button.textContent = '发送验证码'
  }
}

function ensureEmailCodeField() {
  const form = loginForm()
  if (!form || form.querySelector('.email-code')) return

  const row = document.createElement('div')
  row.className = 'email-code'

  const input = document.createElement('input')
  input.type = 'text'
  input.placeholder = '邮箱验证码'
  input.className = 'input-email-code'

  const button = document.createElement('button')
  button.type = 'button'
  button.className = 'email-code-button el-button el-button--primary'
  button.textContent = '发送验证码'
  button.addEventListener('click', () => sendEmailCode(button))

  row.append(input, button)
  const loginButton = form.querySelector('.login-button')
  form.insertBefore(row, loginButton || form.firstChild)
}

export function setupLoginEmailCode() {
  // 仅拦截管理页的发码和登录请求，等待对应的人机验证完成后再提交。
  http().interceptors.request.use(async config => {
    if (config.method !== 'post' || !['/user/login', '/user/email/code'].includes(config.url)) {
      return config
    }
    const form = loginForm()
    const isLogin = config.url === '/user/login'
    try {
      const status = await loadStatus()
      if (isLogin && status.enabled) {
        ensureEmailCodeField()
        const code = emailCodeInput(form)?.value.trim()
        if (code) config.data.code = code
      }
      if (status.turnstile_site_key) {
        config.data.turnstile_token = await turnstileToken(
          form, status.turnstile_site_key, isLogin ? 'login' : 'email_code'
        )
      }
      return config
    } catch (err) {
      // 管理页的错误提示需要请求配置。
      throw Object.assign(new Error(err?.message || '登录验证加载失败，请重试'), { config })
    }
  })

  loadStatus().then(status => {
    if (!status.enabled) return
    new MutationObserver(ensureEmailCodeField).observe(document.body, { childList: true, subtree: true })
    ensureEmailCodeField()
  }).catch(() => message('登录验证加载失败，请重试', 'error'))
}
