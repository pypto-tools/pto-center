'use strict';
const el = id => document.getElementById(id);
const make = (tag, text) => {
  const e = document.createElement(tag);
  if (text !== undefined) e.textContent = text;
  return e;
};
function button(title, fn) {
  const b = make('button', title);
  b.type = 'button';
  b.onclick = () => tryRun(fn);
  return b;
}
let pageGeneration = 0, dialogGeneration = 0;
// Bind feedback to the page and dialog where the operation started.
function notifier() {
  const page = pageGeneration, dialog = dialogGeneration, inDialog = el('dialog').open;
  return (message, kind = 'success') => {
    if (page !== pageGeneration || dialog !== dialogGeneration || inDialog !== el('dialog').open) return false;
    return notices.show(el(inDialog ? 'dialog-notice' : 'notice'), message, kind);
  };
}
async function tryRun(fn) {
  let report = notifier();
  try {
    const pending = fn(report);
    // Some actions open a dialog synchronously, before their first await.
    report = notifier();
    await pending;
  } catch (e) {
    report(e.message, 'error');
  }
}
async function api(path, body) {
  const init = body === undefined ? {} : {
    method: 'POST',
    headers: {'Content-Type': 'application/json', 'X-PTO-Request': '1'},
    body: JSON.stringify(body)
  };
  const response = await webSession.request('/api/' + path, init);
  const text = await response.text();
  let data;
  try {
    data = JSON.parse(text);
  } catch {
    data = {error: text};
  }
  if (!response.ok) throw Object.assign(Error(data.error || response.statusText), {status: response.status});
  return data;
}
const labels = {
  probe: '刷新盘点',
  'read-config': '读取配置',
  'apply-config': '下发配置',
  update: '更新版本',
  install: '首次安装',
  activate: '激活版本',
  rollback: '回退版本'
};
const statuses = {
  queued: '等待派发',
  'waiting-idle': '等待空闲',
  dispatched: '等待回执',
  succeeded: '成功',
  failed: '失败',
  skipped: '跳过',
  conflict: '操作冲突',
  'pending-activation': '待激活',
  unknown: '待核对',
  superseded: '已替代',
  cancelled: '已取消',
  progress: '执行中'
};
const presence = {
  present: '已安装',
  absent: '未安装',
  unknown: '无法判定'
};
const managementStates = {managed: '已受管', adopt: '可原地接管', migrate: '需要迁移', blocked: '接管受阻'};
function managementText(o) {
  const m = o?.management;
  return m ? [managementStates[m.state], m.provider, m.entry].filter(Boolean).join(' · ') : '';
}
function busyReason(o) {
  return Object.values(o?.idleBlockers || {}).find(Boolean);
}
let state, tool, action, chosen = new Map(), fields = [];
const inventoryByNode = new Map();
const toolRepositories = new Map();
const categoryNames = {internal: '内部工具', external: '外部工具', mixed: '多种来源', unknown: '来源未登记'};
let inventoryHost = '';
let previewGeneration = 0, historyRequest = 0, historyEnd = 0, refreshRequest = 0;
let historyCursors = [0], historyMore = false, historyNavigating = false;
function table(target, head, rows) {
  target.replaceChildren();
  const header = target.createTHead().insertRow();
  head.forEach(h => {
    const cell = make('th', h);
    cell.scope = 'col';
    header.append(cell);
  });
  const body = target.createTBody();
  for (const cells of rows) {
    const tr = body.insertRow();
    cells.forEach(v => {
      const td = tr.insertCell();
      if (v instanceof Node)
        td.append(v);
      else
        td.textContent = v;
    });
  }
}
function observation(name, id) {
  return inventoryByNode.get(name)?.get(id);
}
function targetVersion(release) {
  return release.manifest.softwareVersion || release.version;
}
function toolCategory(repository) {
  if (!repository) return 'unknown';
  const slug = repository.toLowerCase();
  return slug.startsWith('pypto-tools/') && slug !== 'pypto-tools/pto-external-tools' ? 'internal' : 'external';
}
function platformTool(id) {
  return ['pto-agent', 'pto-center', 'pto-executor'].includes(id);
}
function installedCategory(id, version) {
  if (platformTool(id)) return 'internal';
  const versions = toolRepositories.get(id);
  return toolCategory(versions?.get(version) || versions?.values().next().value);
}
function modal(title) {
  ++dialogGeneration;
  notices.clear();
  ++previewGeneration;
  el('dialog-title').textContent = title;
  el('dialog-body').replaceChildren();
  if (!el('dialog').open) el('dialog').showModal();
  return el('dialog-body');
}
function finishDialog(control, onClose = refresh) {
  if (!control.isConnected || !el('dialog').open) return;
  el('dialog').close();
  return tryRun(onClose);
}
function display(v) {
  return v === undefined    ? '未设置' :
      typeof v === 'string' ? v :
                              JSON.stringify(v);
}
function connectionText(n) {
  return !n.enrolled ? '未接入' : n.online ? '在线' : '离线';
}
function badge(text, tone = '') {
  const b = make('span', text);
  b.className = 'badge ' + tone;
  return b;
}
function connectionBadge(n) {
  return badge(connectionText(n), !n.enrolled ? 'wait' : n.online ? 'ok' : '');
}
const taskTones = {
  succeeded: 'ok', dispatched: 'active', progress: 'active', queued: 'wait',
  'pending-activation': 'wait', 'waiting-idle': 'wait', failed: 'error', conflict: 'error', unknown: 'wait'
};
function taskBadge(t) {
  const code = t.state === 'dispatched' && t.result?.status === 'progress' ? 'progress' : t.state;
  return badge(statuses[code] || code, taskTones[code]);
}
function installPhaseList(phases, active) {
  const stages = [['preflight', '环境检查'], ['install', '执行安装'], ['verify', '安装验收']];
  const phaseLabels = {running: '执行中', 'not-run': '未执行', waiting: '等待中', unreported: '未上报', conflict: '冲突'};
  const list = make('ol');
  list.className = 'install-phases';
  list.setAttribute('aria-label', '安装阶段');
  stages.forEach(([name, title], index) => {
    const receipt = phases?.[name];
    const waiting = active && !stages.slice(index + 1).some(([later]) => phases?.[later]);
    const state = receipt?.state || (waiting ? 'waiting' : 'unreported');
    const item = make('li');
    item.append(make('span', title), badge(phaseLabels[state] || statuses[state] || state,
      state === 'running' ? 'active' : taskTones[state]));
    if (receipt?.summary || receipt?.code) {
      const reason = make('small', receipt.summary);
      if (receipt.code) reason.append(make('code', receipt.code));
      item.append(reason);
    }
    list.append(item);
  });
  return list;
}
function actionTitle(t) {
  const release = state.tools.find(v => v.digest === t.bundle);
  return releaseActionTitle(release, t.action);
}
function releaseActionTitle(release, id) {
  return labels[id] || release?.manifest.actions?.find(a => a.id === id)?.title || id;
}
function dateText(seconds) {
  return new Date(seconds * 1000).toLocaleString('zh-CN', {hour12: false});
}
function selectOptions(select, entries, preferred = select.value) {
  // Preserve open native menus and focus across background polling.
  const same = select.length === entries.length && entries.every(([value, label, group = ''], i) => {
    const option = select.options[i];
    return option.value === value && option.textContent === label && (option.parentElement.label || '') === group;
  });
  if (!same) {
    const items = document.createDocumentFragment();
    let parent = items, lastGroup = '';
    for (const [value, label, group = ''] of entries) {
      if (group !== lastGroup) {
        parent = group ? make('optgroup') : items;
        if (group) { parent.label = group; items.append(parent); }
        lastGroup = group;
      }
      parent.append(new Option(label, value));
    }
    select.replaceChildren(items);
  }
  const next = entries.some(([value]) => value === preferred) ? preferred : entries[0]?.[0] || '';
  if (select.value !== next) select.value = next;
  select.disabled = !entries.length;
}
function toolReleaseGroups(releases, category = '') {
  const tools = new Map(), order = Object.keys(categoryNames);
  for (const t of releases) {
    const id = t.manifest.id, kind = toolCategory(t.manifest.source?.repository);
    if (category && category !== kind) continue;
    if (!tools.has(id)) tools.set(id, {id, kind, releases: []});
    const group = tools.get(id);
    if (group.kind !== kind) group.kind = 'mixed';
    group.releases.push(t);
  }
  // Keep tool positions stable as versions arrive, and preserve registration order within each tool.
  return [...tools.values()].sort((a, b) => order.indexOf(a.kind) - order.indexOf(b.kind) || a.id.localeCompare(b.id));
}
function selectVersions(select, group, preferred) {
  const entries = group?.releases.map(t => {
    const source = group.kind === 'mixed' ? ' · ' + categoryNames[toolCategory(t.manifest.source?.repository)] : '';
    return [t.digest, t.version + source];
  });
  selectOptions(select, entries || [], preferred);
}
function selectToolReleases(names, versions, releases, preferred = versions.value, category = '') {
  const groups = toolReleaseGroups(releases, category);
  const selected = groups.find(g => g.releases.some(t => t.digest === preferred)) ||
      groups.find(g => g.id === names.value) || groups[0];
  selectOptions(names, groups.map(g => [g.id, g.id, categoryNames[g.kind]]), selected?.id);
  selectVersions(versions, selected, preferred);
  names.onchange = () => {
    selectVersions(versions, groups.find(g => g.id === names.value));
    versions.dispatchEvent(new Event('change'));
  };
}
function stack(first, second) {
  const box = make('div');
  box.className = 'stack';
  box.append(first instanceof Node ? first : make('span', first));
  if (second) box.append(make('small', second));
  return box;
}
function groupText(n) {
  return n.groups.join(' / ') || '未分组';
}
function hostMatches(n, query) {
  const q = query.trim().toLowerCase();
  return [n.name, ...n.groups].some(value => value.toLowerCase().includes(q));
}
function groupChoice(name, checked, change) {
  const label = make('label'), input = make('input');
  input.type = 'checkbox';
  input.value = name;
  input.checked = checked;
  input.onchange = () => change(input.checked);
  label.append(input, make('span', name || '未分组'));
  return label;
}
function groupFilter(id, change) {
  const picker = el(id), summary = picker.querySelector('summary'), menu = picker.querySelector('.group-menu');
  picker.hidden = true;
  const selected = new Set();
  let options = [];
  function caption() {
    summary.textContent = selected.size ? '分组 · ' + selected.size : '分组';
    summary.title = [...selected].map(s => s || '未分组').join(' / ');
  }
  function render() {
    picker.hidden = !selected.size && !options.some(Boolean);
    menu.replaceChildren(make('small', '匹配任一分组'));
    const names = new Set([...options, ...selected]);
    for (const name of names) {
      menu.append(groupChoice(name, selected.has(name), checked => {
        if (checked) selected.add(name); else selected.delete(name);
        caption();
        change();
      }));
    }
    caption();
  }
  return {
    update(names) {
      if (options.length === names.length && names.every((name, i) => name === options[i])) return;
      options = names;
      render();
    },
    matches(n) {
      return !selected.size || (n.groups.length ? n.groups.some(group => selected.has(group)) : selected.has(''));
    },
    clear() {
      selected.clear();
      picker.open = false;
      render();
    }
  };
}

function showTab() {
  ++pageGeneration;
  notices.clear();
  if (el('dialog').open) el('dialog').close();
  let tab = location.hash.slice(1);
  inventoryHost = '';
  if (tab.startsWith('hosts/')) { inventoryHost = tab.slice('hosts/'.length); tab = 'hosts'; }
  const tabs = ['fleet', 'hosts', 'tools', 'workflows', 'history'];
  if (!tabs.includes(tab)) tab = 'fleet';
  for (const id of tabs) el(id).hidden = id !== tab;
  document.querySelectorAll('nav a').forEach(a => {
    if (a.hash === '#' + tab)
      a.setAttribute('aria-current', 'page');
    else
      a.removeAttribute('aria-current');
  });
  document.body.classList.toggle('canvas-view', tab === 'fleet');
  el('page-name').textContent = document.querySelector('nav a[aria-current=page]').textContent;
  el('hosts-title').textContent = inventoryHost ? inventoryHost + ' · 主机详情' : '主机清单';
  el('host-components').hidden = el('host-update-proxy').hidden = true;
  el('host-directory').hidden = el('host-directory-actions').hidden = !!inventoryHost;
  el('host-inventory').hidden = el('host-detail-actions').hidden = !inventoryHost;
  if (tab === 'hosts' && state) fleetTable();
  if (tab === 'fleet' && state) tryRun(updateTopology);
  if (tab === 'workflows' && state) tryRun(() => workflowPage.refresh());
}
function updateTopology() {
  topology.update(state);
  return fleetViews.update(state);
}
async function showAgentVersions(name) {
  const root = modal(name + ' · Agent 版本记录');
  const loading = make('p', '正在读取版本记录');
  root.append(loading);
  const entries = await api('agent-versions?node=' + encodeURIComponent(name));
  if (!loading.isConnected || !el('dialog').open) return;
  if (!entries.length) { loading.textContent = '该主机尚未上报 Agent 版本'; return; }
  const tbl = make('table'), scroll = make('div');
  table(tbl, ['运行版本','平台','首次观察到该变化'], entries.map(e => [e.version,e.platform,dateText(e.seen)]));
  scroll.className = 'scroll'; scroll.append(tbl); loading.replaceWith(scroll);
}
function fleetTable() {
  if (!state) return;
  if (inventoryHost) { renderHostInventory(); return; }
  const ids = [...new Set(['pto-agent', ...state.tools.map(t => t.manifest.id)])];
  const query = el('fleet-filter').value.trim().toLowerCase();
  const nodes = state.nodes.filter(n => hostGroups.matches(n) && hostMatches(n, query));
  const rows = nodes.map(n => {
    const link = button(n.name, () => topology.showHost(n.name));
    link.className = 'host-link ident';
    link.title = '在拓扑中查看 ' + n.name;
    const host = stack(link, groupText(n));
    const inventory = make('a', '主机详情');
    inventory.href = '#hosts/' + n.name;
    inventory.className = 'text-link';
    inventory.setAttribute('aria-label', '查看 ' + n.name + ' 的主机详情、工具清单和更新代理');
    host.append(inventory);
    if (state.role === 'admin') {
      const edit = button('编辑分组', () => editGroups(n));
      edit.className = 'group-edit';
      edit.setAttribute('aria-label', '编辑 ' + n.name + ' 的分组');
      host.append(edit);
      if (n.enrolled) {
        const run = button('运行工作流', () => workflowPage.forNode(n));
        run.className = 'group-edit'; run.setAttribute('aria-label', '在 ' + n.name + ' 上运行工作流');
        host.append(run);
      }
      const remove = button('删除节点', () => confirmNodeRemoval(n));
      remove.className = 'group-edit danger';
      remove.setAttribute('aria-label', '删除节点 ' + n.name);
      host.append(remove);
    }
    return [host, connectionBadge(n), ...ids.map(id => {
      const o = observation(n.name, id);
      if (id === 'pto-agent') {
        if (!o?.runningVersion) return badge('未上报');
        const history = button(o.runningVersion, () => showAgentVersions(n.name));
        history.className = 'group-edit';
        history.setAttribute('aria-label', n.name + ' 的 Agent 版本记录');
        const cell = stack(history, o.platform);
        cell.append(make('small', o.executor ? '已上报 root 执行器' : '未上报 root 执行器'));
        return cell;
      }
      if (!o) return badge('等待盘点', 'wait');
      if (o.presence !== 'present') return badge(presence[o.presence] || '未知');
      const versions = '安装 ' + (o.installedVersion || '未知') + ' / 运行 ' + (o.runningVersion || '未知');
      const cell = stack(versions, o.writtenRevision
          ? '配置写入 ' + o.writtenRevision + ' / 生效 ' + (o.effectiveRevision || '待核实') : '');
      if (o.seen) cell.append(make('small', '盘点 ' + dateText(o.seen)));
      return cell;
    })];
  });
  table(el('matrix'), ['主机 / 分组', '连接', ...ids], rows);
  el('fleet-empty').hidden = rows.length > 0;
  el('fleet-empty').textContent = state.nodes.length ? '没有匹配的主机' : '尚无已登记的主机';
}
function renderHostComponents(node) {
  const panel = el('host-components');
  panel.hidden = !node;
  if (!node) return;
  const agent = observation(node.name, 'pto-agent'), executor = observation(node.name, 'pto-executor');
  const current = executor?.runningVersion;
  el('host-component-versions').textContent = 'Agent · ' + (agent?.runningVersion || '未上报') +
      '　执行器 · ' + (current || (agent?.executor ? '已接入，版本未上报' : '未上报'));
  const allowed = node.enrolled && executor?.capabilities?.includes('update');
  const releases = state.tools.filter(t => t.manifest.id === 'pto-executor' && t.platforms?.includes(executor?.platform));
  const select = el('host-executor-target');
  selectOptions(select, releases.map(t => [t.digest, t.version]), panel.dataset.node === node.name ? select.value : '');
  panel.dataset.node = node.name;
  el('host-executor-controls').hidden = state.role !== 'admin' || !allowed || !releases.length;
  const task = state.tasks.find(t => !t.removedNode && t.node === node.name && t.tool === 'pto-executor' && t.action !== 'probe');
  const active = task && ['queued', 'dispatched'].includes(task.state);
  const hint = !node.enrolled ? '等待节点接入' : !allowed ? '升级 Agent，并用支持网页升级的站点安装包执行一次 --add-executor。' :
      !releases.length ? '请在「工具与配置 → 中心版本」同步含执行器的官方发布包。' : '';
  el('host-executor-status').textContent = [hint, task && ((statuses[task.state] || task.state) + ' · ' +
      task.targetVersion + (task.result?.summary ? ' · ' + task.result.summary : ''))].filter(Boolean).join('　');
  const updateButtons = () => {
    const release = releases.find(t => t.digest === select.value);
    for (const [id, key] of [['update', 'host-executor-upgrade'], ['rollback', 'host-executor-rollback']]) {
      const control = el(key);
      const reason = release && versionActionHint(current, release.version, id);
      control.disabled = !allowed || !release || active || !!reason;
      control.title = active ? '等待上一项执行器任务完成' : reason || '';
      control.onclick = () => tryRun(async () => {
        if (control.disabled || state.role !== 'admin') return;
        const generation = ++previewGeneration;
        const plan = await api('preview', {bundle: release.digest, action: id, nodes: [node.name], registrations: [node.registration]});
        if (generation === previewGeneration && location.hash === '#hosts/' + node.name)
          confirmPlan(plan, release, {id, title: control.textContent}, false);
      });
    }
  };
  select.onchange = updateButtons;
  updateButtons();
}
function renderHostInventory() {
  const node = state.nodes.find(n => n.name === inventoryHost);
  const remove = el('host-delete');
  remove.hidden = !node || state.role !== 'admin';
  remove.onclick = () => tryRun(() => confirmNodeRemoval(node));
  renderHostComponents(node);
  el('host-update-proxy').hidden = !node;
  el('host-proxy-value').textContent = node?.updateProxy || '使用本机默认设置';
  el('host-proxy-test').hidden = el('host-proxy-edit').hidden = !node || state.role !== 'admin';
  el('host-proxy-edit').onclick = () => tryRun(() => editHostProxy(node));
  el('host-proxy-test').onclick = () => tryRun(() => editHostProxy(node, true));
  const tbl = el('host-tools-table');
  tbl.hidden = !node;
  el('host-inventory-empty').hidden = !!node;
  el('host-connection').textContent = node ? groupText(node) + ' · ' +
      (node.enrolled && !node.online ? '离线 · 最近一次盘点' : connectionText(node)) : '';
  if (!node) { tbl.replaceChildren(); return; }
  const reports = inventoryByNode.get(node.name);
  const ids = new Set(['pto-agent', ...state.tools.map(t => t.manifest.id), ...(reports?.keys() || [])]);
  const releases = new Map();
  for (const t of state.tools) if (!releases.has(t.manifest.id)) releases.set(t.manifest.id, t);
  const groups = {internal: [], external: [], unknown: []};
  for (const id of [...ids].sort()) {
    const o = reports?.get(id);
    const kind = installedCategory(id, o?.installedVersion);
    const status = o ? presence[o.presence] || '无法判定' : node.enrolled ? '等待盘点' : '未接入';
    const installation = o?.management ?
        stack(managementText(o), [o.management.reason || o.management.identity, busyReason(o)].filter(Boolean).join(' · ')) : status;
    const row = [id, categoryNames[kind], installation, o?.installedVersion || '—',
      o?.runningVersion || '—', o?.seen ? dateText(o.seen) : '—'];
    const release = releases.get(id), hint = maintenanceHint(node, release);
    if (state.role === 'admin') {
      if (hint && node.enrolled) {
        const status = stack(hint, '目标 ' + targetVersion(release));
        const open = button('查看操作', () => openHostTool(node, release));
        open.className = 'host-tool-link';
        open.setAttribute('aria-label', '查看 ' + node.name + ' 上 ' + id + ' 的操作');
        status.append(open);
        row.push(status);
      } else row.push(hint || '—');
    }
    groups[kind].push(row);
  }
  const headings = ['工具', '来源', '安装状态', '已安装版本', '运行版本', '最近盘点'];
  if (state.role === 'admin') headings.push('最近登记版本的维护状态');
  table(tbl, headings, Object.values(groups).flat());
}
function openHostTool(node, release) {
  targetGroups.clear();
  el('filter').value = node.name;
  el('tool-category').value = '';
  chosen.clear();
  chooseTool(release);
  chosen.set(node.name, node.registration);
  renderToolPicker();
  addEventListener('hashchange', () => el('operations').scrollIntoView({block: 'start'}), {once: true});
  location.hash = 'tools';
}
async function renderHistory(cursors = historyCursors) {
  if (historyNavigating) return;
  const request = ++historyRequest;
  historyNavigating = cursors !== historyCursors;
  if (historyNavigating) {
    el('older').disabled = true;
    el('newer').disabled = true;
  }
  try {
    const cursor = cursors.at(-1);
    const page = cursor ? await api('history?before=' + cursor) : state;
    if (request !== historyRequest) return;
    drawHistory(page.tasks);
    historyCursors = cursors;
    historyEnd = page.tasks.at(-1)?.seq || 0;
    historyMore = page.moreTasks;
  } catch (err) {
    if (request === historyRequest) throw err;
  } finally {
    if (request === historyRequest) {
      historyNavigating = false;
      el('older').disabled = !historyMore;
      el('newer').disabled = historyCursors.length === 1;
    }
  }
}
function drawHistory(tasks) {
  const target = el('history-table');
  const open = new Set([...target.querySelectorAll('details[open]')].map(d => d.dataset.id));
  table(target, ['主机 / 工具', '操作', '状态', '结果', '操作人 / 时间'], tasks.map(t => {
    const details = make('details');
    details.dataset.id = t.taskId;
    details.open = open.has(t.taskId);
    details.append(make('summary', t.result?.summary || '查看详情'));
    if (t.action === 'install') details.append(installPhaseList(t.result?.phases, ['queued', 'dispatched'].includes(t.state)));
    details.append(make('pre', JSON.stringify(t, null, 2)));
    let status = taskBadge(t);
    if (t.state === 'waiting-idle') {
      const retry = t.result?.retryAt;
      status = stack(status, retry ? '预计复查 ' + dateText(retry) : '');
      if (state.role === 'admin') {
        const cancel = button('取消等待', () => cancelWait(t));
        cancel.className = 'cancel-wait';
        status.append(cancel);
      }
    }
    return [stack(t.node + (t.removedNode ? '（已删除）' : ''), t.tool), actionTitle(t), status, details,
            stack(t.actor, dateText(t.created))];
  }));
  el('history-count').textContent = '本页 ' + tasks.length + ' 条';
  el('history-empty').hidden = tasks.length > 0;
}
function cancelWait(t) {
  const root = modal('取消等待');
  root.append(make('p', t.node + ' · ' + t.tool + ' · ' + actionTitle(t)));
  const confirm = button('确认取消等待', async () => {
    confirm.disabled = true;
    try {
      await api('cancel-wait', {taskId: t.taskId});
      await finishDialog(confirm);
    } finally {
      confirm.disabled = false;
    }
  });
  const footer = make('div');
  footer.className = 'dialog-actions';
  footer.append(button('继续等待', () => el('dialog').close()), confirm);
  root.append(footer);
}
async function refresh() {
  const request = ++refreshRequest;
  const response = await api('state');
  if (request !== refreshRequest) return;
  state = response;
  // Older centers report the original single group.
  for (const n of state.nodes) n.groups ??= n.group ? [n.group] : [];
  const groups = [...new Set(state.nodes.flatMap(n => n.groups.length ? n.groups : ['']))].sort();
  for (const filter of [mapGroups, hostGroups, targetGroups]) filter.update(groups);
  inventoryByNode.clear();
  for (const report of state.inventory) {
    if (!inventoryByNode.has(report.node)) inventoryByNode.set(report.node, new Map());
    inventoryByNode.get(report.node).set(report.tool, report);
  }
  toolRepositories.clear();
  // Releases arrive newest first. Keep the exact installed version's source when available.
  for (const release of state.tools) {
    const {manifest} = release;
    if (!toolRepositories.has(manifest.id)) toolRepositories.set(manifest.id, new Map());
    const sources = toolRepositories.get(manifest.id), version = targetVersion(release);
    if (!sources.has(version)) sources.set(version, manifest.source?.repository);
  }
  for (const publisher of state.publishers || []) {
    if (!toolRepositories.has(publisher.tool))
      toolRepositories.set(publisher.tool, new Map([['', publisher.repository]]));
  }
  el('role').hidden = false;
  el('role').textContent = state.role === 'admin' ? '管理员' : '只读用户';
  el('updated').textContent = '刷新于 ' + new Date().toLocaleTimeString('zh-CN', {hour12: false});
  fleetTable();
  document.querySelectorAll('.admin').forEach(
      e => e.hidden = state.role !== 'admin');
  renderCenterUpdate();
  publisherPage.render(state.publishers || [], state.role === 'admin');
  renderToolPicker();
  await renderHistory();
  if (!el('fleet').hidden) await updateTopology();
  if (!el('workflows').hidden) await workflowPage.refresh();
  if (request === refreshRequest) pollError = '';
}
const pickedVersions = new Map();
function toolRow(id) {
  const row = make('div'), label = make('label'), radio = make('input'), versions = make('select');
  row.className = 'tool-row';
  row.dataset.tool = id;
  radio.type = 'radio';
  radio.name = 'active-tool';
  radio.value = id;
  label.append(radio, make('strong', id), make('small'));
  versions.setAttribute('aria-label', id + ' 的发布版本');
  function activate() {
    radio.checked = true;
    pickedVersions.set(id, versions.value);
    if (tool?.digest !== versions.value) chooseTool(state.tools.find(t => t.digest === versions.value));
  }
  radio.onchange = versions.onchange = versions.onclick = activate;
  row.append(label, versions);
  return row;
}
function renderToolPicker() {
  const list = el('tool-list'), category = el('tool-category').value;
  const groups = toolReleaseGroups(state.tools, category);
  const selected = groups.find(g => g.id === tool?.manifest.id) || groups[0];
  const rows = new Map([...list.children].map(row => [row.dataset.tool, row]));
  let digest;
  groups.forEach((group, i) => {
    const {id, kind, releases} = group;
    const row = rows.get(id) || toolRow(id);
    rows.delete(id);
    if (list.children[i] !== row) list.insertBefore(row, list.children[i] || null);
    row.querySelector('small').textContent = categoryNames[kind] + ' · ' + releases.length + ' 个版本';
    const versions = row.querySelector('select');
    const current = releases.some(t => t.digest === tool?.digest) ? tool.digest : pickedVersions.get(id) || '';
    selectVersions(versions, group, current);
    row.querySelector('input').checked = group === selected;
    if (group === selected) digest = versions.value;
  });
  for (const row of rows.values()) row.remove();
  el('tool-count').textContent = groups.length + ' 个工具';
  el('tool-empty').textContent = category ? '尚无已注册的' + categoryNames[category] + '发布包' : '尚无已注册的工具发布包';
  el('tool-empty').hidden = !!selected;
  if (tool?.digest !== digest) chooseTool(state.tools.find(t => t.digest === digest));
  else targets();
}
let centerRequest, centerSending = false;
function renderCenterUpdate() {
  const info = state.centerUpdate, panel = el('center-update');
  panel.hidden = !info;
  if (!info) return;
  el('center-running').textContent = info.running + ' · ' + info.platform;
  const available = info.releases.filter(tool => tool.platforms.includes(info.platform));
  const select = el('center-target');
  selectOptions(select, available.map(t => [t.digest, t.version]));
  const last = info.last;
  el('center-result').textContent = last ? '最近一次切换 · ' + last.expected + ' → ' + last.version + ' · ' + last.summary :
      !info.managed ? '中心机执行器未启用' : !available.length ? '等待注册本机架构的中心签名包' : '';
  const updateButtons = () => {
    const target = available.find(tool => tool.digest === select.value);
    const disabled = !info.managed || centerSending ||
        ['queued', 'running'].includes(last?.state);
    const upgrade = el('center-upgrade');
    upgrade.value = target?.action === 'switch' ? 'switch' : 'update';
    upgrade.textContent = upgrade.value === 'switch' ? '切换到所选版本' : '更新中心';
    upgrade.disabled = disabled || target?.action !== upgrade.value;
    el('center-rollback').disabled = disabled || target?.action !== 'rollback';
  };
  select.onchange = updateButtons;
  updateButtons();
}
async function switchCenter(action, report) {
  const bundle = el('center-target').value, expected = state.centerUpdate.running;
  if (!centerRequest || centerRequest.action !== action || centerRequest.bundle !== bundle || centerRequest.expected !== expected) {
    const bytes = crypto.getRandomValues(new Uint8Array(32));
    const id = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('');
    centerRequest = {id, action, bundle, expected};
  }
  centerSending = true;
  renderCenterUpdate();
  try {
    const result = await api('center-update', centerRequest);
    centerRequest = undefined;
    state.centerUpdate.last = result;
    renderCenterUpdate();
    try {
      await refresh();
    } catch (e) {
      report('中心切换请求已受理，刷新状态失败：' + e.message, 'error');
    }
  } finally {
    centerSending = false;
    renderCenterUpdate();
  }
}
function chooseTool(next) {
  ++previewGeneration;
  if (next?.manifest.id !== tool?.manifest.id) chosen.clear();
  tool = next;
  el('tool-current').textContent = tool ? tool.manifest.id + ' · ' + tool.version : '';
  el('operations').hidden = !tool;
  action = null;
  fields = [];
  el('executor-grants').hidden = !Object.keys(next?.manifest.systemActions || {}).length || state.role !== 'admin';
  el('executor-grants').onclick = () => tryRun(() => editToolGrants(next));
  if (!tool) return;
  el('actions').replaceChildren();
  const all = [
    ...tool.manifest.capabilities.filter(x => x !== 'validate-config')
        .map(id => ({
               id,
               title: labels[id],
               supportsBatch: true,
               effect: ['probe', 'read-config'].includes(id) ? 'read' : 'change'
             })),
    ...(tool.manifest.actions || [])
  ];
  let first;
  for (const a of all) {
    if (a.effect === 'change' && state.role !== 'admin') continue;
    const b = button(a.title, () => selectAction(a, b));
    b.dataset.action = a.id;
    b.setAttribute('aria-pressed', 'false');
    el('actions').append(b);
    if (!first || a.id === 'probe') first = [a, b];
  }
  if (first) selectAction(...first);
}
function matches(n) {
  return targetGroups.matches(n) && hostMatches(n, el('filter').value);
}
function grantHint(n, release, id) {
  const operation = release.manifest.systemActions?.[id];
  if (!operation) return '';
  if (state.role !== 'admin') return '需要管理员权限';
  const grants = state.toolGrants?.[release.digest];
  if (!grants?.actions?.[id]) return '授权信息不可用，请刷新';
  const groups = n.groups.length ? n.groups : [''];
  const allowed = groups.filter(g => grants.actions[id].includes(g));
  const signed = operation === 'signed-maintenance';
  const approved = signed && groups.some(g => grants.program.includes(g));
  if (!allowed.length) {
    const title = ({install: '安装', update: '更新', rollback: '回退', 'custom.adopt': '接管'})[id] || releaseActionTitle(release, id);
    return '缺少' + (signed && !approved ? '维护程序批准和' : '') + title + '授权';
  }
  if (signed && !allowed.some(g => grants.program.includes(g)))
    return approved ? '请在同一分组批准维护程序和动作' : '缺少维护程序批准';
  return '';
}
function supportsAdoption(release) {
  return release.manifest.systemActions?.['custom.adopt'] === 'signed-maintenance' &&
      release.manifest.actions?.some(a => a.id === 'custom.adopt-check' && a.effect === 'read');
}
function targetHint(n, id = action?.id, release = tool) {
  if (!n.enrolled) return '未接入';
  const {manifest} = release, o = observation(n.name, manifest.id);
  if (id && n.online && n.updateProxy && !n.canProxy && !platformTool(manifest.id))
    return '当前 Agent 不支持更新代理，请先升级 Agent';
  if (manifest.id === 'pto-agent' || manifest.id === 'pto-executor') {
    const component = manifest.id === 'pto-executor' ? '执行器' : 'Agent';
    if (!o?.platform) return '尚未上报' + component + '版本';
    if (id && id !== 'probe') {
      if (!o.capabilities?.includes(id)) return component + '未启用托管升级';
      if (!release.platforms?.includes(o.platform)) return '发布包缺少 ' + o.platform + ' 程序';
    }
  }
  if (!id || id === 'probe') return '';
  if (id === 'custom.adopt-check' && manifest.actions?.some(a => a.id === id && a.effect === 'read')) return '';
  if (!o) return '等待盘点';
  if (o.presence === 'unknown') return o.management?.reason || '无法判定，请刷新盘点';
  if (id === 'install' && o.presence !== 'absent') return presence[o.presence] || '无法判定';
  if (id !== 'install' && o.presence !== 'present') return presence[o.presence] || '无法判定';
  const adoption = supportsAdoption(release);
  const agent = observation(n.name, 'pto-agent'), operation = manifest.systemActions?.[id];
  if (id === 'custom.adopt' && adoption && !agent?.adoptionReady)
    return '请先升级 Agent 和执行器以支持接管与等待空闲';
  if (o.capabilities && !o.capabilities.includes(id)) {
    if (o.management?.reason) return o.management.reason;
    if (id === 'custom.adopt' && adoption) return o.management?.state === 'managed' ? '已受管' : '请先运行接管检查';
    if (id === 'update' || id === 'rollback') {
      if (adoption && o.capabilities.includes('custom.adopt')) return '需先接管已有安装';
      if (!o.capabilities.includes('update') && !o.capabilities.includes('rollback')) {
        if (adoption && !agent?.adoptionReady) return '仅盘点，接管前请升级 Agent 和执行器';
        return adoption ? '仅盘点，请先运行接管检查' : '仅盘点，请选择支持接管的发布包';
      }
    }
    return '当前安装不支持' + releaseActionTitle(release, id);
  }
  if (id === 'custom.adopt' && adoption) {
    if (!o.management || !['migrate', 'adopt'].includes(o.management.state)) return '请先运行接管检查';
    if (o.management.state === 'migrate') {
      if (!o.management.destination?.trim()) return '缺少迁移目标入口，请重新检查';
      if (o.installedVersion !== targetVersion(release) &&
          versionActionHint(o.installedVersion, targetVersion(release), 'update')) return '接管迁移只能选择相同或更高版本';
    }
  }
  const direction = versionActionHint(o.installedVersion, targetVersion(release), id);
  if (direction) return direction;
  if (operation && !agent?.executor) return '尚未上报 root 执行器';
  if (operation === 'signed-maintenance' && !agent?.signedMaintenance)
    return '请先升级 Agent 和执行器以支持签名维护程序';
  return grantHint(n, release, id);
}
function maintenanceHint(n, release) {
  if (state.role !== 'admin' || !release?.manifest.systemActions?.update) return '';
  const o = observation(n.name, release.manifest.id);
  if (o?.presence === 'absent' && release.manifest.systemActions.install)
    return targetHint(n, 'install', release) || '可首次安装';
  if (supportsAdoption(release) && o?.capabilities?.includes('custom.adopt')) {
    const reason = targetHint(n, 'custom.adopt', release);
    return reason ? '需要接管 · ' + reason : '可接管，请核对接管检查结果';
  }
  return targetHint(n, 'update', release) || '可更新到 ' + targetVersion(release);
}
function versionActionHint(installed, targetVersion, id) {
  if (id !== 'update' && id !== 'rollback') return '';
  const current = state.versionOrder?.[installed], target = state.versionOrder?.[targetVersion];
  if (installed === targetVersion) return '已是目标版本';
  if (Number.isInteger(current) && Number.isInteger(target)) {
    if (target === current) return '与目标版本优先级相同';
    if (target < current && id === 'update') return '目标版本较低，应选择回退';
    if (target > current && id === 'rollback') return '目标版本较高，应选择更新';
  }
  return '';
}
function eligible(n) {
  return !targetHint(n);
}
function renderReadiness(scope) {
  const box = el('tool-readiness');
  box.hidden = !tool.manifest.systemActions?.update || state.role !== 'admin' ||
      !['probe', 'update'].includes(action?.id) || !scope.length;
  if (box.hidden) return;
  const reasons = new Map(), ready = [];
  for (const node of scope) {
    if (!targetHint(node, 'update')) ready.push(node);
    else {
      const reason = maintenanceHint(node, tool);
      reasons.set(reason, (reasons.get(reason) || 0) + 1);
    }
  }
  const summary = make('strong', (chosen.size ? '已选' : '当前范围') + ' ' + scope.length + ' 台，' + ready.length + ' 台可更新');
  const detail = make('ul');
  for (const [reason, count] of [...reasons].sort((a, b) => b[1] - a[1]).slice(0, 3))
    detail.append(make('li', count + ' 台 · ' + reason));
  if (reasons.size > 3) detail.append(make('li', '其余原因见各主机的盘点信息'));
  box.replaceChildren(summary, detail);
  if (ready.length && reasons.size && action.id === 'probe') {
    const pick = button('只选可更新的主机', () => {
      chosen = new Map(ready.map(n => [n.name, n.registration]));
      updateVersionButtons();
      el('actions').querySelector('[data-action="update"]').click();
    });
    box.append(pick);
  }
}
function updateVersionButtons() {
  const scope = state.nodes.filter(n => chosen.size ? chosen.has(n.name) : matches(n));
  const blockedReasons = new Set();
  let versionActionAvailable = false;
  for (const b of el('actions').querySelectorAll('[data-action="update"],[data-action="rollback"]')) {
    const reasons = new Set(scope.map(n => targetHint(n, b.dataset.action)));
    const anyEligible = reasons.delete('');
    b.disabled = !anyEligible || (chosen.size > 0 && reasons.size > 0);
    b.title = '';
    if (b.disabled) {
      b.title = reasons.size === 1 ? reasons.values().next().value :
          chosen.size ? '所选主机无法统一执行此操作，请分别选择' : '当前范围没有可以执行此操作的主机';
      if (chosen.size) reasons.forEach(reason => blockedReasons.add(reason));
    } else {
      versionActionAvailable = true;
    }
  }
  if (versionActionAvailable || !blockedReasons.size) return '';
  return blockedReasons.size === 1 ? blockedReasons.values().next().value : '所选主机没有共同可用的版本操作，请分别选择';
}
function selectionSummary() {
  const versionHint = updateVersionButtons();
  renderReadiness(state.nodes.filter(n => chosen.size ? chosen.has(n.name) : matches(n)));
  const size = chosen.size;
  const hidden = state.nodes.filter(n => chosen.has(n.name) && !matches(n)).length;
  const missingField = action?.id === 'apply-config' && !fields.some(f => f.toggle.checked);
  const count = '已选 ' + size + ' 台';
  if (el('selected-count').textContent !== count) el('selected-count').textContent = count;
  const hint = size ? count + (hidden ? '，其中 ' + hidden + ' 台在筛选外' : '') : '请选择目标机器';
  const detail = missingField && size ? '请选择配置字段' :
      ['probe', 'update', 'rollback'].includes(action?.id) ? versionHint : '';
  const summary = detail ? hint + ' · ' + detail : hint;
  if (el('selection-summary').textContent !== summary) el('selection-summary').textContent = summary;
  el('preview').disabled = !action || !size || missingField;
  el('none').disabled = !size;
  el('all').disabled = !state.nodes.some(n => matches(n) && eligible(n) && !chosen.has(n.name));
}
function targets() {
  if (!tool) return;
  if (action?.id === 'update' || action?.id === 'rollback') {
    updateVersionButtons();
    if (el('actions').querySelector('.chosen:disabled')) {
      // A refresh or a new filter can invalidate the direction. Return to the read-only
      // action so a mixed selection stays visible and needs a new operator choice.
      el('actions').querySelector('[data-action="probe"]').click();
      return;
    }
  }
  const allowed = new Map(state.nodes.filter(eligible).map(n => [n.name, n.registration]));
  for (const [name, registration] of chosen) {
    if (allowed.get(name) !== registration) {
      chosen.delete(name);
      ++previewGeneration;
    }
  }
  const single = action?.supportsBatch === false;
  const list = el('targets'), focus = document.activeElement.dataset.target;
  list.replaceChildren();
  const filtered = state.nodes.filter(matches);
  for (const n of filtered) {
    const label = make('label'), cb = make('input');
    cb.type = single ? 'radio' : 'checkbox';
    cb.name = 'target-node';
    cb.dataset.target = n.name;
    cb.checked = chosen.has(n.name);
    cb.disabled = !allowed.has(n.name);
    cb.onchange = () => {
      ++previewGeneration;
      if (single) chosen.clear();
      if (cb.checked) chosen.set(n.name, n.registration);
      else chosen.delete(n.name);
      updateBaselines();
      selectionSummary();
    };
    const o = observation(n.name, tool.manifest.id);
    const why = cb.disabled && n.enrolled ? targetHint(n) : '';
    const version = o?.installedVersion ? '已安装 ' + o.installedVersion : '';
    const busy = o?.idleBlockers?.[action?.id] || (action?.effect === 'read' && busyReason(o));
    const readiness = action?.id === 'probe' && n.enrolled ? maintenanceHint(n, tool) : '';
    const hint = why || [readiness || o?.management?.reason, busy && '等待空闲 · ' + busy].filter(Boolean).join(' · ');
    label.append(cb, stack(n.name, [groupText(n), version, managementText(o), hint].filter(Boolean).join(' · ')), connectionBadge(n));
    list.append(label);
    if (focus === n.name) cb.focus({preventScroll: true});
  }
  if (!filtered.length) {
    const empty = make('p', state.nodes.length ? '没有匹配的机器' : '尚无已登记的机器');
    empty.className = 'empty';
    list.append(empty);
  }
  el('all').hidden = single;
  updateBaselines();
  selectionSummary();
}
function selectAction(a, b) {
  if (action?.id === a.id) return;
  ++previewGeneration;
  action = a;
  if (a.supportsBatch === false && chosen.size > 1) chosen.clear();
  fields = [];
  el('actions').querySelectorAll('button').forEach(x => {
    x.classList.toggle('chosen', x === b);
    x.setAttribute('aria-pressed', String(x === b));
  });
  targets();
  form();
}
// Resolve JSON Pointer fragments (including escaped keys) and local anchors.
// Validation of the full schema remains on the center and agent.
function fieldSchema(root, source, seen = new Set()) {
  if (!source || typeof source !== 'object') return {};
  if (!source.$ref || seen.has(source)) return source;
  seen.add(source);
  if (!source.$ref.startsWith('#')) return source;
  const fragment = decodeURIComponent(source.$ref.slice(1));
  let ref = root;
  if (fragment.startsWith('/')) {
    for (const part of fragment.slice(1).split('/')) {
      const key = part.replaceAll('~1', '/').replaceAll('~0', '~');
      if (!ref || !Object.hasOwn(ref, key)) return source;
      ref = ref[key];
    }
  } else if (fragment) {
    const pending = [root];
    ref = null;
    while (pending.length) {
      const value = pending.pop();
      if (value.$anchor === fragment || value.$dynamicAnchor === fragment) { ref = value; break; }
      for (const child of Object.values(value)) {
        if (child && typeof child === 'object') pending.push(child);
      }
    }
  }
  const target = fieldSchema(root, ref, seen);
  const merged = {...target, ...source};
  if (target.required && source.required)
    merged.required = [...new Set([...target.required, ...source.required])];
  if (target.properties && source.properties) {
    merged.properties = Object.assign(Object.create(null), target.properties);
    for (const [name, local] of Object.entries(source.properties)) {
      const inherited = target.properties[name];
      merged.properties[name] = local === true && inherited !== undefined ? inherited
          : inherited && typeof local === 'object' ? {...inherited, ...local} : local;
    }
  }
  return merged;
}
function jsonField(s) {
  return !!s.enum || !['integer', 'number', 'string'].includes(s.type);
}
function setValue(input, s, value) {
  input.value = value === undefined ? '' : jsonField(s) ? JSON.stringify(value) : String(value);
}
function schemaField(key, s) {
  const wrap = make('div'), label = make('label'), toggle = make('input');
  wrap.className = 'field';
  toggle.type = 'checkbox';
  label.append(toggle, document.createTextNode(s.title || key));
  wrap.append(label);
  if (s.description) wrap.append(make('small', s.description));
  let input;
  if (s.enum || s.type === 'boolean') {
    input = make('select');
    for (const v of s.enum || [true, false]) input.append(new Option(display(v), JSON.stringify(v)));
  } else if (jsonField(s)) {
    input = make('textarea');
  } else {
    input = make('input');
    input.type = ['integer', 'number'].includes(s.type) ? 'number' : 'text';
    if (s.type === 'number') input.step = 'any';
  }
  input.setAttribute('aria-label', s.title || key);
  wrap.append(input);
  return {key, s, wrap, toggle, input};
}
function updateBaselines() {
  if (action?.id !== 'apply-config') return;
  for (const f of fields) {
    const all = [...chosen.keys()].map(n => observation(n, tool.manifest.id)
        ?.configBySchema?.[tool.manifest.configSchemaVersion]?.[f.key]);
    const same = all.every(x => JSON.stringify(x) === JSON.stringify(all[0]));
    f.baseline.textContent = all.length ? '当前值 · ' + (same ? display(all[0]) : '多个值') : '';
    if (!f.edited) setValue(f.input, f.s, same ? all[0] : undefined);
  }
}
function form() {
  const area = el('inputs');
  area.replaceChildren();
  fields = [];
  if (!action || !tool) return;
  const config = action.id === 'apply-config';
  const schema = config ? tool.schema : action.inputSchema;
  const layout = fieldSchema(schema, schema);
  const required = layout.required || [];
  for (const [key, property] of Object.entries(layout.properties || {})) {
    const s = fieldSchema(schema, property);
    const field = schemaField(key, s);
    const {wrap, toggle, input} = field;
    toggle.checked = !config && required.includes(key);
    toggle.disabled = !config && required.includes(key);
    field.baseline = make('small');
    if (config) input.before(field.baseline);
    else if (s.default !== undefined) setValue(input, s, s.default);
    field.edited = false;
    toggle.onchange = () => {
      field.edited = true;
      ++previewGeneration;
      selectionSummary();
    };
    input.oninput = () => {
      field.edited = true;
      ++previewGeneration;
      toggle.checked = true;
      selectionSummary();
    };
    area.append(wrap);
    fields.push(field);
  }
  updateBaselines();
  selectionSummary();
}
function values(source = fields) {
  const result = Object.create(null);
  for (const {key, s, toggle, input} of source) {
    if (!toggle.checked) continue;
    let v = input.value;
    if (jsonField(s)) {
      try { v = JSON.parse(v); } catch { throw Error((s.title || key) + ' 需要有效的 JSON 值'); }
    } else if (['integer', 'number'].includes(s.type)) {
      if (v === '' || !Number.isFinite(Number(v)))
        throw Error(key + ' 需要数字');
      v = Number(v);
    }
    result[key] = v;
  }
  return result;
}
async function preview() {
  if (!tool || !action || !chosen.size)
    throw Error('请先选择工具、操作和目标机器');
  const v = values();
  const selectedAction = action;
  const generation = ++previewGeneration;
  const cfg = selectedAction.id === 'apply-config';
  let plan;
  try {
    plan = await api('preview', {
      bundle: tool.digest,
      action: selectedAction.id,
      nodes: [...chosen.keys()],
      registrations: [...chosen.values()],
      params: cfg ? {} : v,
      values: cfg ? v : {}
    });
  } catch (err) {
    if (generation === previewGeneration) throw err;
    return;
  }
  if (generation !== previewGeneration) return;
  confirmPlan(plan, tool, selectedAction, cfg);
}
function showMaintenanceImpact(root, tasks) {
  const notices = new Set();
  let mayWait = false;
  for (const t of tasks) {
    const o = observation(t.node, t.tool);
    const source = t.adoption || (['update', 'rollback'].includes(t.action) && o?.management?.state === 'managed' && o.management);
    if (source?.impact) notices.add(source.impact);
    if (o?.idleBlockers?.[t.action]) mayWait = true;
  }
  for (const notice of notices) root.append(make('p', notice));
  if (mayWait) root.append(make('p', '忙碌的主机会自动复查，空闲后继续。可在「发布记录」中取消等待。'));
}
function confirmPlan(plan, release, selectedAction, cfg) {
  const root = modal('确认发布 · ' + selectedAction.title);
  const context = make('p', release.manifest.id + ' · ' + release.version + ' · ' + plan.tasks.length + ' 台目标机器');
  context.className = 'preview-context';
  const scroll = make('div');
  scroll.className = 'scroll';
  const tbl = make('table');
  const adoption = plan.tasks.some(t => t.adoption);
  const rows = plan.tasks.map(t => {
    const o = observation(t.node, t.tool);
    const wait = o?.idleBlockers?.[t.action];
    if (t.adoption) {
      const source = t.adoption;
      const change = source.state === 'migrate' ? '迁移到 ' + t.targetVersion : '原地接管，保留 ' + source.version;
      const details = stack(change, [source.destination, wait && '等待空闲 · ' + wait].filter(Boolean).join(' · '));
      if (t.params && Object.keys(t.params).length) details.append(make('small', '操作参数 · ' + JSON.stringify(t.params)));
      return [t.node, stack(source.version + ' · ' + source.identity, source.entry), details];
    }
    if (wait && !cfg) return [t.node, t.targetVersion, stack(JSON.stringify(t.params || {}), '等待空闲 · ' + wait)];
    if (!cfg) return [t.node, t.targetVersion, JSON.stringify(t.params || {})];
    const changes = make('div');
    changes.className = 'changes';
    for (const [key, value] of Object.entries(t.values)) {
      const title = fields.find(f => f.key === key)?.s.title || key;
      const change = stack(display(t.expected?.[key]) + ' → ' + display(value), title);
      change.title = key;
      changes.append(change);
    }
    return [t.node, t.targetVersion, changes];
  });
  table(tbl, adoption ? ['目标机器', '原安装', '接管方式'] : ['目标机器', '目标版本', cfg ? '字段变更' : '操作参数'], rows);
  scroll.append(tbl);
  root.append(context, scroll);
  showMaintenanceImpact(root, plan.tasks);
  const send = button('发布到 ' + plan.tasks.length + ' 台机器', async () => {
    send.disabled = true;
    try {
      await api('publish', {id: plan.id});
      ++historyRequest;
      historyNavigating = false;
      historyCursors = [0];
      el('dialog').close();
      location.hash = 'history';
      await refresh();
    } finally {
      send.disabled = false;
    }
  });
  send.className = 'primary';
  const footer = make('div');
  footer.className = 'dialog-actions';
  footer.append(button('返回修改', () => el('dialog').close()), send);
  root.append(footer);
}
function register() {
  const root = modal('注册工具发布包');
  const file = make('input');
  file.type = 'file';
  file.accept = '.json';
  const fileLabel = make('label', '已签名的发布包');
  fileLabel.append(file);
  root.append(
      fileLabel, button('注册文件', async () => {
        if (!file.files[0]) throw Error('请选择发布包');
        const b = JSON.parse(await file.files[0].text());
        await api('register', b);
        await finishDialog(file);
      }));
  const inputs =
      ['GitHub 仓库（owner/repository）', '完整提交 ID', '发布包相对路径'].map(t => {
        const l = make('label', t), i = make('input');
        l.append(i);
        root.append(l);
        return i;
      });
  root.append(button('从 GitHub 导入', async () => {
    await api('import', {
      repository: inputs[0].value,
      commit: inputs[1].value,
      path: inputs[2].value
    });
    await finishDialog(inputs[0]);
  }));
}
function groupEditor(root, current) {
  const selected = new Set(current);
  const names = new Set(state.nodes.flatMap(n => n.groups).concat(current).sort());
  const field = make('fieldset'), choices = make('div'), entry = make('div'), input = make('input');
  field.className = 'group-editor';
  choices.className = 'group-choices';
  entry.className = 'group-entry';
  input.placeholder = '新分组名称';
  input.setAttribute('aria-label', input.placeholder);
  function draw() {
    choices.replaceChildren(...[...names].map(name => groupChoice(name, selected.has(name), checked => {
      if (checked) selected.add(name); else selected.delete(name);
    })));
  }
  function add() {
    const name = input.value.trim();
    if (!name) return;
    names.add(name);
    selected.add(name);
    input.value = '';
    draw();
  }
  input.onkeydown = e => {
    if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); add(); }
  };
  entry.append(input, button('添加分组', add));
  field.append(make('legend', '所属分组（可多选）'), choices, entry);
  root.append(field);
  draw();
  return () => { add(); return [...selected]; };
}
function editToolGrants(release) {
  const bundle = release.digest, expected = state.toolGrants?.[bundle];
  if (!expected) throw Error('无法读取授权，请刷新页面');
  const {manifest, maintenanceDigest} = release;
  const root = modal('管理授权 · ' + manifest.id);
  root.append(make('p', manifest.source.repository + ' · ' + release.version));
  const columns = [];
  if (maintenanceDigest) {
    const program = make('div');
    program.className = 'program-review';
    const digest = make('code', maintenanceDigest);
    digest.className = 'ident';
    const download = button('下载维护程序', () => downloadFile(
        '/api/maintenance-program?' + new URLSearchParams({bundle}), manifest.id + '-maintenance'));
    if (release.publisher) {
      const key = make('span', release.publisher.publicKey);
      key.className = 'ident';
      program.append(make('small', '签名公钥'), key);
    }
    program.append(make('small', '维护程序 SHA-256'), digest, download);
    root.append(program, make('p', '请核对维护程序，在同一分组勾选程序和所需动作。程序内容不变时，后续版本可沿用批准。'));
    columns.push({id: 'program', title: '维护程序', selected: new Set(expected.program)});
  }
  const order = ['install', 'update', 'rollback', 'custom.adopt'];
  const ids = [...new Set([...order.filter(id => manifest.systemActions[id]), ...Object.keys(manifest.systemActions)])];
  for (const id of ids) {
    const operation = manifest.systemActions[id];
    columns.push({id, title: releaseActionTitle(release, id), operation, selected: new Set(expected.actions[id])});
  }
  const editor = make('fieldset'), scroll = make('div'), matrix = make('table');
  editor.className = 'group-editor grant-editor';
  scroll.className = 'scroll';
  matrix.setAttribute('aria-label', '分组授权');
  const head = matrix.createTHead().insertRow();
  head.append(make('th', '主机分组'));
  for (const col of columns) {
    const th = make('th', col.title);
    if (col.operation) {
      th.append(make('small', col.id));
      th.title = col.operation;
    }
    th.scope = 'col';
    head.append(th);
  }
  const body = matrix.createTBody();
  const warning = make('p');
  warning.setAttribute('role', 'status');
  warning.className = 'grant-warning';
  function checkApprovals() {
    const missing = new Set();
    for (const row of body.rows) {
      const approved = row.querySelector('[data-grant="program"]')?.checked;
      columns.forEach((col, index) => {
        if (col.operation !== 'signed-maintenance') return;
        const cell = row.cells[index + 1];
        const pending = cell.querySelector('input').checked && !approved;
        cell.classList.toggle('pending-approval', pending);
        if (pending) missing.add(row.cells[0].textContent);
      });
    }
    warning.textContent = missing.size ? [...missing].join('、') + ' 尚未批准维护程序，标记的动作在这些分组中暂不能执行。' : '';
  }
  function appendGroup(name) {
    const row = body.insertRow();
    const label = name || '未分组';
    const th = make('th', label);
    th.scope = 'row';
    row.append(th);
    for (const col of columns) {
      const cb = make('input');
      cb.type = 'checkbox';
      cb.value = name;
      cb.dataset.grant = col.id;
      cb.setAttribute('aria-label', label + ' · ' + col.title);
      cb.checked = col.selected.has(name);
      cb.onchange = () => {
        if (cb.checked) col.selected.add(name);
        else col.selected.delete(name);
        checkApprovals();
      };
      const cell = row.insertCell(), labelText = make('label');
      labelText.append(cb, make('span', col.title));
      cell.append(labelText);
    }
    return row;
  }
  const names = new Set(state.nodes.flatMap(n => n.groups).concat(columns.flatMap(c => [...c.selected])).sort());
  names.add('');
  for (const name of names) appendGroup(name);
  checkApprovals();
  scroll.append(matrix);
  const entry = make('div'), input = make('input');
  entry.className = 'group-entry';
  input.placeholder = '新分组名称';
  input.setAttribute('aria-label', input.placeholder);
  function add() {
    const name = input.value.trim();
    if (!name) return;
    if (names.has(name)) throw Error('已列出该分组，请直接勾选需要的权限');
    names.add(name);
    input.value = '';
    appendGroup(name).querySelector('input').focus();
  }
  input.onkeydown = e => {
    if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); tryRun(add); }
  };
  entry.append(input, button('添加分组', add));
  editor.append(make('legend', '允许执行的 root 操作'), scroll, warning, entry);
  const save = button('保存授权', async () => {
    if (save.disabled) return;
    if (input.value.trim()) throw Error('请先添加分组并勾选权限，或清空新分组名称');
    const groups = {program: [], actions: {}};
    for (const col of columns) {
      if (col.operation) groups.actions[col.id] = [...col.selected];
      else groups.program = [...col.selected];
    }
    editor.disabled = save.disabled = true;
    try {
      await api('tool-grants', {bundle, maintenanceDigest, expected, groups});
      await finishDialog(save);
    } finally {
      editor.disabled = save.disabled = false;
    }
  });
  save.className = 'primary';
  const footer = make('div');
  footer.className = 'grant-footer';
  footer.append(make('small', '授权覆盖组内所有主机，包括以后加入的主机。取消勾选并保存即可撤销。'), save);
  root.append(editor, footer);
}
function confirmNodeRemoval(node) {
  const root = modal('删除节点 · ' + node.name);
  root.append(make('p', node.enrolled ?
      '删除后，该机将从主机清单和拓扑移除，Agent 凭据随即失效。排队任务会取消，已派发任务的结果需在原机核对。发布记录保留。' :
      '删除后，该节点将从主机清单和拓扑移除，原注册码随即失效。可以使用相同名称重新注册。'));
  const actions = make('div');
  actions.className = 'dialog-actions';
  const cancel = button('取消', () => el('dialog').close());
  const confirm = button('确认删除', async () => {
    if (confirm.disabled) return;
    confirm.disabled = true;
    try {
      await api('delete-node', {name: node.name, registration: node.registration});
      if (confirm.isConnected && el('dialog').open) {
        el('dialog').close();
        if (location.hash === '#hosts/' + node.name) {
          history.replaceState(null, '', '#hosts');
          showTab();
        }
        notifier()('已删除节点 ' + node.name);
      }
      await refresh();
    } finally {
      confirm.disabled = false;
    }
  });
  confirm.className = 'danger confirm-delete';
  actions.append(cancel, confirm);
  root.append(actions);
  cancel.focus();
}

function editGroups(node) {
  const root = modal('编辑分组 · ' + node.name);
  const groups = groupEditor(root, node.groups);
  const save = button('保存分组', async () => {
    await api('node-groups', {name: node.name, registration: node.registration, expectedGroups: node.groups, groups: groups()});
    await finishDialog(save);
  });
  root.append(save);
}
function editHostProxy(node, testOnOpen = false) {
  const root = modal(node.name + ' · 更新代理');
  const form = make('form'), label = make('label', '代理地址'), input = make('input');
  form.className = 'host-proxy-form';
  const original = node.updateProxy || '';
  input.type = 'url';
  input.placeholder = 'http://127.0.0.1:7890';
  input.value = original;
  input.maxLength = 512;
  input.spellcheck = false;
  input.setAttribute('aria-describedby', 'proxy-help');
  label.append(input);
  const help = make('p', '填写此机可访问的 HTTP 或 HTTPS 代理，可先测试再保存。留空时测试 Agent 直连，保存空值会恢复本机默认设置。');
  help.id = 'proxy-help'; help.className = 'subtle';
  const save = make('button', '保存代理');
  save.type = 'submit'; save.className = 'primary';
  const test = button('测试连接', runCheck), actions = make('div'), results = make('div');
  actions.className = 'panel-actions'; actions.append(test, save);
  results.className = 'proxy-check-results';
  results.setAttribute('role', 'status');
  input.oninput = () => results.replaceChildren();
  function setBusy(busy) { input.disabled = test.disabled = save.disabled = busy; }
  async function runCheck() {
    if (test.disabled || !input.reportValidity()) return;
    const proxy = input.value.trim();
    setBusy(true);
    results.textContent = '正在从 ' + node.name + (proxy ? ' 通过此代理测试…' : ' 直连测试…');
    try {
      const sites = await api('test-node-update-proxy', {name: node.name, registration: node.registration, proxy});
      if (!form.isConnected || !el('dialog').open) return;
      const tbl = make('table');
      tbl.setAttribute('aria-label', '站点连通性测试结果');
      table(tbl, ['站点', '结果', '耗时'], sites.map(s => {
        const detail = [s.httpStatus && 'HTTP ' + s.httpStatus, s.problem].filter(Boolean).join(' · ');
        return [s.site, stack(badge(s.problem ? '失败' : '可达', s.problem ? 'error' : 'ok'), detail), s.elapsedMs + ' ms'];
      }));
      const route = proxy ? '通过 ' + proxy : 'Agent 直连';
      const reached = sites.filter(s => !s.problem).length;
      results.replaceChildren(make('p', route + ' · ' + reached + '/' + sites.length + ' 个站点可达'), tbl);
    } catch (error) {
      results.replaceChildren();
      throw error;
    } finally { setBusy(false); }
  }
  form.onsubmit = event => {
    event.preventDefault();
    if (save.disabled) return;
    const proxy = input.value.trim();
    setBusy(true);
    tryRun(async () => {
      try {
        await api('node-update-proxy', {name: node.name, registration: node.registration, expected: original, proxy});
        await finishDialog(save);
      } finally {
        setBusy(false);
      }
    });
  };
  form.append(label, help, actions, results); root.append(form);
  if (testOnOpen) return runCheck();
  input.focus();
}
function invite() {
  const root = modal('注册节点'), name = make('input'), label = make('label', '节点名称');
  label.append(name);
  root.append(label);
  const groups = groupEditor(root, []);
  root.append(button('生成一次性注册码', async () => {
    const r = await api('invite', {name: name.value, groups: groups()});
    root.replaceChildren(make('p', '将注册码交给这台机器的 Agent。'), make('pre', r.invite));
    await refresh();
  }));
}
const narrowNav = matchMedia('(max-width: 760px)');
function setSidebar(open) {
  document.body.classList.toggle('nav-closed', !open);
  el('sidebar').inert = !open;
  const toggle = el('nav-toggle');
  toggle.setAttribute('aria-expanded', String(open));
  toggle.title = open ? '收起侧栏' : '展开侧栏';
  toggle.setAttribute('aria-label', toggle.title);
}
setSidebar(!narrowNav.matches);
narrowNav.addEventListener('change', () => setSidebar(!narrowNav.matches));
el('nav-toggle').onclick = () => setSidebar(document.body.classList.contains('nav-closed'));
el('sidebar').addEventListener('click', event => {
  if (narrowNav.matches && event.target.closest('a')) setSidebar(false);
});
document.addEventListener('keydown', event => {
  if (event.key === 'Escape' && narrowNav.matches && !document.body.classList.contains('nav-closed')) {
    setSidebar(false);
    el('nav-toggle').focus();
  }
});
const mapGroups = groupFilter('map-groups', () => topology.filterChanged());
const hostGroups = groupFilter('host-groups', fleetTable);
const targetGroups = groupFilter('target-groups', targets);
const topology = createTopology();
const fleetViews = createFleetViews(() => topology.redraw());
const workflowPage = createWorkflowPage();
document.addEventListener('click', event => {
  for (const picker of document.querySelectorAll('.group-picker[open]')) {
    if (!picker.contains(event.target)) picker.open = false;
  }
});
document.addEventListener('keydown', event => {
  const picker = event.target.closest('.group-picker[open]');
  if (event.key === 'Escape' && picker) {
    picker.open = false;
    picker.querySelector('summary').focus();
  }
});
document.querySelector('.skip').onclick = e => { e.preventDefault(); el('main').focus(); };
el('fleet-filter').oninput = fleetTable;
el('host-invite').onclick = invite;
el('invite').onclick = invite;
el('register').onclick = register;
el('platform-sync').onclick = () => tryRun(async report => {
  el('platform-sync').disabled = true;
  try {
    const tools = await api('platform-sync', {});
    report('已登记 ' + tools.map(t => t.manifest.id + ' ' + t.version).join('、'));
    await refresh();
  } finally {
    el('platform-sync').disabled = false;
  }
});
el('center-upgrade').onclick = () => tryRun(report => switchCenter(el('center-upgrade').value, report));
el('center-rollback').onclick = () => tryRun(report => switchCenter('rollback', report));
el('refresh').onclick = () => tryRun(() => refresh());
el('logout').onclick = () => tryRun(webSession.logout);
async function downloadFile(path, name) {
  const response = await webSession.request(path);
  if (!response.ok) throw Error('下载文件失败（HTTP ' + response.status + '）');
  const link = make('a');
  link.href = URL.createObjectURL(await response.blob());
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 1000);
}
el('download-workflow').onclick = () => tryRun(() => downloadFile('/tool-release.yml', 'publish-tool.yml'));
el('close').onclick = () => el('dialog').close();
el('dialog').addEventListener('close', () => {
  if (!el('dialog').open) notices.clear(el('dialog-notice'));
});
el('dialog').addEventListener('input', () => notices.clear(el('dialog-notice')));
el('new-publisher').onclick = () => publisherPage.open();
el('preview').onclick = () => tryRun(preview);
el('tool-category').onchange = () => { if (state) renderToolPicker(); };
el('filter').oninput = targets;
el('all').onclick = () => {
  ++previewGeneration;
  state.nodes.filter(n => matches(n) && eligible(n))
      .forEach(n => chosen.set(n.name, n.registration));
  targets();
};
el('none').onclick = () => {
  ++previewGeneration;
  chosen.clear();
  targets();
};
el('older').onclick = () => tryRun(() => {
  if (!historyEnd || el('older').disabled) return;
  return renderHistory([...historyCursors, historyEnd]);
});
el('newer').onclick = () => tryRun(() => {
  if (historyCursors.length > 1 && !el('newer').disabled)
    return renderHistory(historyCursors.slice(0, -1));
});
el('sync').onclick = () => tryRun(async () => {
  const page = pageGeneration, dialog = dialogGeneration;
  const rows = await api('sync', {});
  if (page !== pageGeneration || dialog !== dialogGeneration) return;
  const root = modal('仓库同步结果');
  if (!rows.length)
    root.append(make('p', '从 GitHub 导入发布包后，该来源将定期同步。'));
  for (const r of rows)
    root.append(make('p', r.repository + ' · ' + r.path + ' · ' + r.message));
  await tryRun(refresh);
});
addEventListener('hashchange', () => { ++previewGeneration; showTab(); });
showTab();
let pollError = '', polling = false;
async function pollRefresh() {
  if (polling) return;
  const report = notifier();
  polling = true;
  try {
    await refresh();
  } catch (e) {
    if (e.message !== pollError && report(e.message, 'error')) pollError = e.message;
  } finally {
    polling = false;
  }
}
pollRefresh();
setInterval(() => {
  if (!document.hidden && !el('dialog').open) pollRefresh();
}, 8000);
