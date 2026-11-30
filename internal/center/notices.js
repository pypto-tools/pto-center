'use strict';
const notices = (() => {
  let current, timer;

  function clear(target = current) {
    if (!current || target !== current) return;
    clearTimeout(timer);
    current.replaceChildren();
    current = null;
  }

  function show(target, message, kind = 'info') {
    if (!target?.isConnected || !message) return false;
    const previousFocus = document.activeElement;
    clear();
    const label = document.createElement('span');
    label.textContent = message;
    const dismiss = document.createElement('button');
    dismiss.type = 'button';
    dismiss.textContent = '×';
    dismiss.setAttribute('aria-label', '关闭提示');
    dismiss.title = '关闭提示';
    function close() {
      if (!dismiss.isConnected) return;
      const restoreFocus = document.activeElement === dismiss;
      clear(target);
      if (restoreFocus) {
        const fallback = target.closest('dialog')?.querySelector('#close') || document.querySelector('#password, #main');
        const origin = previousFocus?.isConnected && previousFocus !== document.body ? previousFocus : fallback;
        origin?.focus({preventScroll: true});
      }
    }
    dismiss.onclick = close;
    current = target;
    target.dataset.kind = kind;
    target.replaceChildren(label, dismiss);
    timer = setTimeout(close, kind === 'error' ? 12000 : 5000);
    return true;
  }

  return {show, clear};
})();
