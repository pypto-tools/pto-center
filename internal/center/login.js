'use strict';
const webSession = (() => {
  const storageKey = 'pto-center.web-session';
  const form = document.getElementById('login-form');
  const message = document.getElementById('login-message');
  let token = '';
  try { token = sessionStorage.getItem(storageKey) || ''; } catch { /* Memory-only session. */ }

  function remember(next) {
    token = next;
    try {
      if (next) sessionStorage.setItem(storageKey, next);
      else sessionStorage.removeItem(storageKey);
    } catch { /* The session still works until this document is closed. */ }
  }
  function setPath(path) {
    if (location.pathname !== path) history.replaceState(null, '', path + location.search + location.hash);
  }
  function endSession() {
    remember('');
    setPath('/login');
    if (!form.isConnected) location.reload();
  }
  async function request(path, init = {}) {
    const used = token;
    const headers = new Headers(init.headers);
    headers.set('X-PTO-Request', '1');
    headers.set('Authorization', 'Bearer ' + used);
    const response = await fetch(path, {...init, headers, mode: 'same-origin', credentials: 'omit', redirect: 'error'});
    if (response.status === 401 && used === token) endSession();
    return response;
  }
  function openConsole() {
    notices.clear(message);
    setPath('/');
    document.title = 'PTO Center · 服务器工具管理';
    const content = document.getElementById('console-content');
    document.getElementById('sign-in').replaceWith(content.content);
    content.remove();
    for (const src of ['/topology.js', '/fleet-views.js', '/workflows.js', '/publishers.js', '/app.js']) {
      const script = document.createElement('script');
      script.async = false;
      script.src = src;
      script.onerror = () => notices.show(document.getElementById('notice'), '控制台加载失败，请刷新页面。', 'error');
      document.head.append(script);
    }
  }
  form.addEventListener('input', () => notices.clear(message));
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (form.inert) return;
    form.inert = true;
    notices.show(message, '正在登录…');
    try {
      const response = await fetch('/api/login', {
        method: 'POST', mode: 'same-origin', credentials: 'omit', redirect: 'error',
        headers: {'Content-Type': 'application/json', 'X-PTO-Request': '1'},
        body: JSON.stringify({username: form.elements.username.value, password: form.elements.password.value})
      });
      if (!response.ok) {
        if (response.status === 401) form.elements.password.value = '';
        throw Error(response.status === 401 ? '账号或密码错误，请重新输入。' : '登录失败，请稍后重试。');
      }
      const result = await response.json();
      remember(result.token);
      form.reset();
      openConsole();
    } catch (error) {
      notices.show(message, error instanceof TypeError ? '无法连接 PTO Center，请检查 NetBird 连接后重试。' : error.message, 'error');
    } finally {
      form.inert = false;
      if (form.isConnected) form.elements.password.focus();
    }
  });
  async function resume() {
    if (!token) {
      setPath('/login');
      return;
    }
    form.inert = true;
    notices.show(message, '正在核对登录状态…');
    try {
      const response = await request('/api/version');
      if (response.ok) openConsole();
      else notices.show(message, response.status === 401 ? '登录已过期，请重新登录。' : '暂时无法核对登录状态，请刷新重试。', 'error');
    } catch {
      notices.show(message, '无法连接 PTO Center，请检查 NetBird 连接后重试。', 'error');
    } finally {
      form.inert = false;
    }
  }
  async function logout() {
    const response = await request('/api/logout', {method: 'POST'});
    if (!response.ok && response.status !== 401) throw Error('退出登录失败，请重试。');
    if (response.ok) endSession();
  }
  addEventListener('pageshow', event => { if (event.persisted) location.reload(); });
  resume();
  return {request, logout};
})();
