"use strict";
const $ = id => document.getElementById(id);
const el = (tag, text, cls) => {
  const node = document.createElement(tag);
  if (text != null) node.textContent = String(text);
  if (cls) node.className = cls;
  return node;
};
const pages = {
  dashboard: ['概览', '查看网关配置与今日请求用量'],
  channels: ['上游渠道', '维护上游服务连接及认证信息'],
  routes: ['模型路由', '管理公开模型与上游模型映射'],
  reasoning: ['思考等级映射', '配置跨协议思考等级映射和思考预算转换'],
  'circuit-breaker': ['渠道熔断', '配置上游渠道熔断与模型兜底，查看熔断历史'],
  keys: ['下游密钥', '管理客户端访问权限与模型白名单'],
  'secret-vault': ['会话密钥保险库', '管理会话密钥保护、保留期限与占位符记录'],
  usage: ['用量统计', '按下游密钥和模型查看请求、Token 和缓存用量'],
  logs: ['请求日志', '查询请求记录'],
  'upstream-errors': ['异常日志', '查询上游和下游失败详情'],
  'ip-access': ['IP 黑白名单', '管理全局下游 API 的来源 IP 访问限制'],
  settings: ['设置', '管理日志保留和数据清理']
};
const protocols = { chat:'OpenAI Chat', responses:'OpenAI Responses', anthropic:'Anthropic', gemini:'Gemini' };
const initialLogView = () => ({key:'', model:'', channel:'', direction:'', stage:'', upstreamStatus:'', limit:50,
  cursors:[''], models:[], channels:[], stages:[], upstreamStatuses:[]});
const state = { page:sessionStorage.getItem('admin-page') || 'dashboard', config:null, generation:0, period:'today', from:'', to:'',
  logs:initialLogView(), 'upstream-errors':initialLogView(),
  routes:{ query:'', page:1, size:20 }, reasoning:{ source:'', drafts:new Map(), pending:null, budgetPending:null },
  usageTrendFilters:{ key:null, model:null }, expandedUsage:{ key:new Set(), model:new Set() } };
if (!Object.hasOwn(pages,state.page)) state.page='dashboard';
const refreshPages = new Set(['dashboard','usage','logs']);
let autoRefreshBusy = false;
let autoRefreshTimer = null;
let navigating = false;

function canAutoRefresh() {
  return !$('app').hidden && !document.hidden && !$('editor').open && !$('discovery').open &&
    !bubbleVisible() && !document.querySelector('.trend-graph:hover .trend-tooltip:not([hidden])') &&
    !document.activeElement?.matches('input,select,textarea,.token-number,.usage-expand,.dashboard button,.trend-graph');
}
const num = n => Number(n || 0).toLocaleString('zh-CN');
const { token:tokenNum, integer:tokenInteger, grouped:groupedInteger, percent:cachePercent, totals:usageTotals,
  parseJSON:parseTokenResponse, usageTable, logFilters, logPage, upstreamStatusLabel, hideBubble, bubbleVisible } = window.UsageDisplay;
const path = (collection,id) => `/${collection}/${encodeURIComponent(id)}`;
const defaultPublicModelID = (channelID,upstreamModelID) => `${channelID}-${upstreamModelID}`.replace(/[^a-zA-Z0-9_.:-]+/g,'-').slice(0,128);
async function api(endpoint, method='GET', body, signal) {
  const options = { method, signal, credentials:'same-origin', cache:'no-store', headers:{ Accept:'application/json' } };
  if (method !== 'GET') {
    options.headers['Content-Type'] = 'application/json';
    if (typeof body?.token_limit === 'bigint') {
      const { token_limit, ...fields } = body;
      // Keep the server's JSON field numeric while preserving the full int64.
      const json = JSON.stringify(fields);
      options.body = `${json.slice(0,-1)}${json === '{}' ? '' : ','}"token_limit":${token_limit}}`;
    } else {
      options.body = JSON.stringify(body ?? {});
    }
  }
  const response = await fetch('/api/admin' + endpoint, options);
  const hasTokenMetrics = method === 'GET' && /^\/(?:config|usage|logs)(?:\?|$)/.test(endpoint);
  const payload = await (hasTokenMetrics ? response.text().then(parseTokenResponse) : response.json()).catch(() => ({}));
  if (!response.ok) {
    if (response.status === 401 && endpoint !== '/login') showLogin();
    throw new Error(payload.error || `请求失败 (${response.status})`);
  }
  return payload;
}
function showLogin() {
  state.generation++;
  finishNavigation();
  state.config = null;
  state.routes = { query:'', page:1, size:20 };
  state.reasoning = { source:'', drafts:new Map(), pending:null, budgetPending:null };
  state.logs = initialLogView();
  state['upstream-errors'] = initialLogView();
  state.usageTrendFilters = {key:null,model:null};
  hideBubble();
  setMenuOpen(false);
  $('app').hidden = true;
  $('login').hidden = false;
  $('content').replaceChildren();
  $('editor').close();
  $('discovery').close();
  $('password').focus();
}
function showApp() {
  $('login').hidden = true;
  $('app').hidden = false;
  $('password').value = '';
  navigate(state.page,{refreshLogFilters:true});
  if (autoRefreshTimer) clearInterval(autoRefreshTimer);
  autoRefreshTimer = setInterval(()=>{
    if (navigating || $('app').hidden || document.hidden) return;
    if (state.page === 'circuit-breaker') {
      void refreshCircuitHistory();
      return;
    }
    if (autoRefreshBusy || !refreshPages.has(state.page) || !canAutoRefresh()) return;
    autoRefreshBusy = true;
    refreshData().finally(() => { autoRefreshBusy = false; });
  },10000);
}
function notice(text='', error=false) {
  $('notice').textContent = text;
  $('notice').className = error ? 'error' : '';
  $('notice').hidden = !text;
}
function button(text, handler, cls='') {
  const b = el('button', text, cls);
  b.type = 'button';
  b.addEventListener('click', () => Promise.resolve().then(handler).catch(e => notice(e.message,true)));
  return b;
}
function panel(title, action) {
  const box = el('div', null, 'panel');
  const bar = el('div',null,'toolbar');
  bar.append(el('h2',title));
  if (action) bar.append(action);
  box.append(bar);
  return box;
}
function table(headers, rows) {
  const wrapper = el('div',null,'table-wrap');
  const t = el('table');
  const head = el('thead');
  const hr = el('tr');
  headers.forEach(h => {
    const th = el('th');
    if (h instanceof Node) th.append(h); else th.textContent = h;
    hr.append(th);
  });
  head.append(hr);
  const body = el('tbody');
  rows.forEach(values => {
    const tr = el('tr');
    values.forEach(value => {
      const td = el('td');
      if (value instanceof Node) td.append(value); else td.textContent = value ?? '—';
      tr.append(td);
    });
    body.append(tr);
  });
  if (!rows.length) {
    const tr = el('tr');
    const td = el('td','暂无数据','empty');
    td.colSpan = headers.length;
    tr.append(td); body.append(tr);
  }
  t.append(head,body); wrapper.append(t); return wrapper;
}
function actions(...buttons) { const box = el('div',null,'actions'); box.append(...buttons); return box; }
function enabled(value) { return el('span',value ? '启用' : '停用',`pill${value ? ' ok' : ''}`); }
function select(options,value) {
  const s = el('select');
  options.forEach(([id,label]) => { const option = el('option',label); option.value = id; s.append(option); });
  s.value = value ?? ''; return s;
}
function field(name,label,value='',opts={}) {
  const wrap = el('div',null,'field');
  const l = el('label',label); l.htmlFor = `field-${name}`;
  let input = opts.options ? select(opts.options,value) : el(opts.textarea ? 'textarea' : 'input');
  input.id = l.htmlFor; input.name = name;
  if (!opts.options && !opts.textarea) input.type = opts.type || 'text';
  if (input.type === 'checkbox') input.checked = Boolean(value); else input.value = value ?? '';
  input.required = !!opts.required; input.readOnly = !!opts.readOnly;
  if (opts.min != null) input.min = opts.min;
  if (opts.placeholder) input.placeholder = opts.placeholder;
  if (opts.help) wrap.append(l,input,el('small',opts.help)); else wrap.append(l,input);
  return wrap;
}
let saveEditor = null;
function editor(title, fields, save, {actionsAtTop=false}={}) {
  $('editor-title').textContent = title;
  const fieldList = $('editor-fields');
  const actionBar = $('editor-actions');
  fieldList.replaceChildren(...fields);
  if (actionsAtTop) fieldList.before(actionBar);
  else $('editor-form').append(actionBar);
  actionBar.classList.toggle('editor-actions-top',actionsAtTop);
  $('editor-error').textContent = '';
  saveEditor = save;
  $('editor').showModal();
}
function value(name) { const input = $('editor-form').elements.namedItem(name); return input.type === 'checkbox' ? input.checked : input.value; }
function splitEntries(text) { return [...new Set(text.split(/[\n,，]/).map(v => v.trim()).filter(Boolean))]; }
function listValue(name) { return splitEntries(value(name)); }
async function remove(collection,id,label) {
  const prompt = collection === 'keys'
    ? `确定停用「${label}」？该密钥将无法继续使用，但已有请求日志和用量记录会保留。`
    : `确定删除「${label}」？`;
  if (!confirm(prompt)) return;
  await api(path(collection,id),'DELETE'); await navigate(state.page);
  notice(collection==='keys'?'密钥已停用，历史日志和用量已保留':'操作成功');
}
function channelEditor(row) {
  const r = row || {};
  editor(row ? '编辑渠道' : '新增渠道',[
    field('id','渠道 ID',r.id,{required:true,readOnly:!!row}), field('name','名称',r.name,{required:true}),
    field('protocol','协议',r.protocol || 'chat',{options:Object.entries(protocols)}),
    field('base_url','上游地址',r.base_url,{required:true}), field('api_key','上游 API Key','',{type:'password',help:row ? '留空保持原密钥' : ''}),
    field('proxy_url','代理地址（可选）',r.proxy_url)
  ],async () => api(path('channels',value('id').trim()),'PUT',Object.fromEntries(['name','protocol','base_url','api_key','proxy_url'].map(k => [k,value(k)]))));
}
function discoverModels(channel) {
  const dialog = $('discovery');
  const endpoint = path('channels',channel.id);
  const header = el('header',null,'dialog-header');
  const title = el('h2',`发现模型 · ${channel.name || channel.id}`);
  title.id = 'discovery-title';
  const close = button('关闭',()=>dialog.close());
  header.append(title,close);
  const status = el('p',null,'muted');
  status.setAttribute('role','status');
  const results = el('div');
  const search = el('input');
  search.type = 'search';
  search.placeholder = '搜索模型 ID 或名称…';
  search.setAttribute('aria-label','搜索发现的模型');
  search.addEventListener('input',renderEntries);
  let entries = [];
  let busy = false;
  const active = () => dialog.open && header.isConnected;
  const setSelection = checked => {
    if (busy) return;
    entries.forEach(entry=>{entry.checkbox.checked = checked;});
    updateControls();
  };
  const selectAll = button('全选',()=>setSelection(true));
  const selectNone = button('全不选',()=>setSelection(false));
  const retryScan = button('重新扫描',scan);
  const save = button('保存勾选',saveSelection,'primary');
  dialog.replaceChildren(header,status,search,actions(retryScan,selectAll,selectNone,save),results);
  dialog.oncancel = event => { if (busy) event.preventDefault(); };
  dialog.showModal();
  return scan();

  function setStatus(text,error=false) {
    status.textContent = text;
    status.className = error ? 'error' : 'muted';
  }
  function updateControls() {
    const checked = entries.filter(entry=>entry.checkbox.checked).length;
    close.disabled = busy;
    selectAll.hidden = selectNone.hidden = save.hidden = entries.length === 0;
    selectAll.disabled = busy || checked === entries.length;
    selectNone.disabled = busy || checked === 0;
    save.disabled = busy || !entries.some(entry=>entry.checkbox.checked !== Boolean(entry.routeIDs.length));
    entries.forEach(entry=>{
      entry.checkbox.disabled = busy;
      entry.alias.disabled = busy;
    });
  }
  async function scan() {
    if (busy) return;
    busy = true;
    retryScan.hidden = true;
    updateControls();
    setStatus('正在扫描上游模型…');
    try {
      const [result, config] = await Promise.all([api(endpoint+'/scan'),api('/config')]);
      if (!active()) return;
      const routes = new Map();
      for (const route of config.models || []) {
        if (route.channel_id !== channel.id) continue;
        const id = channel.protocol === 'gemini' ? route.upstream_model.replace(/^models\//,'') : route.upstream_model;
        if (!routes.has(id)) routes.set(id,[]);
        routes.get(id).push(route.id);
      }
      entries = (result.models || []).map(model=>{
        const routeIDs = routes.get(model.id) || [];
        const checkbox = el('input');
        checkbox.type = 'checkbox';
        checkbox.checked = routeIDs.length > 0;
        checkbox.setAttribute('aria-label',`选择 ${model.id}`);
        checkbox.addEventListener('change',updateControls);
        const alias = el('textarea',null,'discovery-alias');
        alias.value = defaultPublicModelID(channel.id,model.id);
        alias.rows = 3;
        alias.maxLength = 128;
        alias.setAttribute('aria-label',`${model.id} 的公开模型 ID`);
        alias.addEventListener('keydown',event=>{ if (event.key === 'Enter') event.preventDefault(); });
        alias.addEventListener('input',()=>{ alias.value = alias.value.replace(/[\r\n]/g,''); });
        return {model,checkbox,alias,routeIDs};
      });
      renderEntries();
      if (entries.length) setStatus('勾选要保留或新增的模型。取消勾选的已有路由将在保存时删除。');
      else {
        setStatus('上游未返回可发现的模型。');
        retryScan.hidden = false;
      }
    } catch (error) {
      if (!active()) return;
      setStatus(`扫描失败：${error.message}`,true);
      retryScan.hidden = false;
    } finally {
      busy = false;
      if (active()) updateControls();
    }
  }
  async function saveSelection() {
    if (!active() || save.disabled) return;
    const additions = entries.filter(entry=>entry.checkbox.checked && !entry.routeIDs.length);
    const removals = entries.filter(entry=>!entry.checkbox.checked && entry.routeIDs.length);
    const models = additions.map(({model,alias})=>({upstream_model:model.id,id:alias.value.trim()}));
    const invalidIndex = models.findIndex(model=>!/^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$/.test(model.id));
    if (invalidIndex !== -1) {
      setStatus(`公开模型 ID 无效：${models[invalidIndex].upstream_model}。请以字母或数字开头，并只使用字母、数字、下划线、点、冒号或连字符。`,true);
      if (additions[invalidIndex].alias.isConnected) additions[invalidIndex].alias.focus();
      return;
    }
    const delete_ids = removals.flatMap(entry=>entry.routeIDs);
    if (delete_ids.length && !confirm(`确定删除 ${num(delete_ids.length)} 条未勾选的模型路由？这些路由也会从下游密钥的模型白名单中移除。`)) return;
    busy = true;
    updateControls();
    setStatus('正在保存勾选…');
    try {
      await api(endpoint+'/import','POST',{models,delete_ids});
      additions.forEach((entry,index)=>{entry.routeIDs = [models[index].id];});
      removals.forEach(entry=>{entry.routeIDs = [];});
      if (!active()) return;
      renderEntries();
      setStatus('勾选已保存。');
    } catch (error) {
      if (active()) setStatus(`保存失败：${error.message}`,true);
    } finally {
      busy = false;
      if (active()) updateControls();
    }
  }
  function renderEntries() {
    const query = search.value.trim().toLocaleLowerCase();
    const visible = entries.filter(({model,alias,routeIDs})=>
      `${model.id} ${model.name || ''} ${routeIDs.length ? routeIDs.join(' ') : alias.value}`.toLocaleLowerCase().includes(query));
    const wrapped = text => {
      const value = el('span',text,'discovery-text');
      value.title = text;
      return value;
    };
    results.replaceChildren(visible.length ? table(['选择','上游模型 ID','名称','公开模型 ID'],visible.map(({model,checkbox,alias,routeIDs})=>[
      checkbox,wrapped(model.id),wrapped(model.name || '—'),routeIDs.length ? wrapped(routeIDs.join('、')) : alias
    ])) : el('p','没有匹配的模型。','empty'));
  }
}
function routeEditor(row) {
  const r = row || {};
  editor(row ? '编辑模型路由' : '新增模型路由',[
    field('id','公开模型 ID',r.id,{required:true,readOnly:!!row,help:row ? '' : '默认按“上游渠道-上游模型”生成，可自行修改。'}),
    field('channel_id','上游渠道',r.channel_id,{options:[['','请选择'],...state.config.channels.map(c=>[c.id,c.name || c.id])],required:true}),
    field('upstream_model','上游模型',r.upstream_model,{required:true,help:'选择渠道后自动扫描，可输入模型 ID 或名称查找，也可手动填写。'}),
    field('capabilities','能力列表',(r.capabilities || []).join('\n'),{textarea:true,help:'每行一个能力，可留空'}),
    field('enabled','启用',r.enabled ?? true,{type:'checkbox'})
  ],async () => api(path('models',value('id').trim()),'PUT',{channel_id:value('channel_id'),upstream_model:value('upstream_model'),capabilities:listValue('capabilities'),enabled:value('enabled')}));
  const {elements} = $('editor-form');
  const channel = elements.namedItem('channel_id');
  const upstream = elements.namedItem('upstream_model');
  if (!row) {
    const id = elements.namedItem('id');
    let previous = '';
    const refreshDefault = () => {
      const channelID = channel.value;
      const modelID = upstream.value.trim();
      const next = channelID && modelID ? defaultPublicModelID(channelID,modelID) : '';
      if (!id.value || id.value === previous) id.value = next;
      previous = next;
    };
    channel.addEventListener('change',refreshDefault);
    upstream.addEventListener('input',refreshDefault);
  }
  upstreamModelSuggestions(channel,upstream);
}
function upstreamModelSuggestions(channel, input) {
  const dialog = $('editor');
  const suggestions = el('datalist');
  suggestions.id = 'upstream-model-suggestions';
  const status = el('small');
  status.id = 'upstream-model-scan-status';
  status.setAttribute('role','status');
  input.setAttribute('list',suggestions.id);
  input.setAttribute('aria-describedby',status.id);
  input.autocomplete = 'off';
  input.parentElement.append(suggestions,status);
  let pending;
  dialog.addEventListener('close',()=>pending?.abort(),{once:true});
  async function refreshSuggestions() {
    pending?.abort();
    suggestions.replaceChildren();
    const id = channel.value;
    if (!id) {
      status.textContent = '';
      return;
    }
    status.textContent = '正在扫描此渠道的模型…';
    const { signal } = pending = new AbortController();
    const active = () => !signal.aborted && dialog.open && input.isConnected && channel.value === id;
    try {
      const result = await api(path('channels',id)+'/scan','GET',undefined,signal);
      if (!active()) return;
      const models = result.models || [];
      const options = document.createDocumentFragment();
      for (const {id:modelID,name} of models) {
        const option = el('option');
        option.value = modelID;
        if (name && name !== modelID) option.label = name;
        options.append(option);
      }
      suggestions.append(options);
      status.textContent = models.length ? `已发现 ${num(models.length)} 个模型。` : '此渠道未返回模型，可以手动填写。';
    } catch (error) {
      if (active()) status.textContent = `扫描失败：${error.message}。仍可手动填写。`;
    }
  }
  channel.addEventListener('change',refreshSuggestions);
  refreshSuggestions();
}
function localDateTime(dateString) {
  if (!dateString) return '';
  const date = new Date(dateString);
  if (Number.isNaN(date.getTime())) return '';
  const pad = value => String(value).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth()+1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}
function parseKeyTokenLimit(input) {
  const text = input.trim();
  if (!text) return 0n;
  const match = /^(\d+)(?:\.(\d+))?\s*([MBT])?$/i.exec(text);
  if (!match || (match[2] && !match[3])) {
    throw new Error('请输入非负整数或带 M、B、T 的额度，例如 1.5B。');
  }
  const [, whole, fraction = '', unit = ''] = match;
  const places = { '':0, M:6, B:9, T:12 }[unit.toUpperCase()];
  const decimal = fraction.replace(/0+$/, '');
  if (decimal.length > places) throw new Error('额度换算后必须是整数 Token。');
  const limit = BigInt(whole + decimal.padEnd(places, '0'));
  if (limit > 9_223_372_036_854_775_807n) throw new Error('累计 Token 上限不能超过 9223372036854775807。');
  return limit;
}

function keyEditor(row) {
  const r = row || {};
  const choices = el('div',null,'field');
  const modelHeading = el('label','允许访问的模型');
  choices.append(modelHeading);
  const search = el('input'); search.type = 'search'; search.placeholder = '搜索公开模型、上游渠道或上游模型…'; search.setAttribute('aria-label','搜索允许访问的模型');
  const clearModels = button('清空模型授权',()=>{
    allModels.checked = false;
    modelChoices.forEach(({check})=>{check.checked = false;});
    syncAllModels();
  });
  const modelFilters = el('div',null,'filters');
  modelFilters.append(search,clearModels);
  const allModelsWrap = el('label',null,'model-choice');
  const allModels = el('input'); allModels.type = 'checkbox'; allModels.name = 'all-models'; allModels.checked = Boolean(r.all_models);
  allModelsWrap.append(allModels,el('span','允许访问所有模型'));
  choices.append(allModelsWrap);
  const modelDetails = el('div');
  const modelList = el('div',null,'key-model-list');
  modelList.tabIndex = 0;
  modelList.setAttribute('role','group');
  modelList.setAttribute('aria-label','可选模型列表');
  modelDetails.append(modelFilters,modelList,el('small','未选择任何模型时，此密钥不能访问模型。'));
  choices.append(modelDetails);
  const modelChoices = [];
  const selectedModels = new Set(r.models || []);
  const models = new Map(state.config.models.map(m=>[m.id,m]));
  selectedModels.forEach(id=>{if(!models.has(id))models.set(id,{id,channel_id:''});});
  const channelName = id => state.config.channels.find(channel=>channel.id===id)?.name || id || '未知渠道';
  const ordered = [...models].sort(([a],[b])=>Number(selectedModels.has(b))-Number(selectedModels.has(a)));
  for (const [id,model] of ordered) {
    const label = el('label',null,'model-choice');
    const check = el('input'); check.type = 'checkbox'; check.name = 'allowed-model'; check.value = id; check.checked = selectedModels.has(id);
    const info = el('span',null,'model-choice-info');
    const channel = `上游渠道：${channelName(model.channel_id)}`;
    info.append(el('strong',id),el('small',channel));
    label.title = `${id} · ${channel}`;
    label.append(check,info); modelList.append(label);
    modelChoices.push({label,check,haystack:`${id} ${model.upstream_model || ''} ${channelName(model.channel_id)}`.toLocaleLowerCase()});
  }
  const filterModels = () => {
    const query = search.value.trim().toLocaleLowerCase();
    modelChoices.forEach(item=>{ item.label.hidden = !item.haystack.includes(query); });
    modelList.scrollTop = 0;
  };
  const syncAllModels = () => { modelDetails.hidden = modelHeading.hidden = allModels.checked; };
  search.addEventListener('input',filterModels);
  search.addEventListener('keydown',event=>{if (event.key === 'Enter' && !event.isComposing) event.preventDefault();});
  allModels.addEventListener('change',syncAllModels);
  syncAllModels();
  const ipAccess = ipAccessEditor(r.ip_access || {mode:'off',blacklist:[],whitelist:[]});
  const tokenLimit = field('token_limit','累计 Token 上限',r.token_limit || '',{
    help:'支持整数或 M（百万）、B（十亿）、T（万亿）后缀，例如 1.5B。留空或填 0 表示不限。'
  });
  editor(row ? '编辑下游密钥' : '新增下游密钥',[
    field('name','名称',r.name,{required:true}),
    field('enabled','启用',r.enabled ?? true,{type:'checkbox'}),
    field('expires_at','到期时间',localDateTime(r.expires_at),{type:'datetime-local',help:'按浏览器本地时间设置，留空表示长期有效。'}),
    tokenLimit,
    choices,
    ipAccess.node
  ],async () => {
    const policy = ipAccess.payload();
    if (policy.mode === 'whitelist' && !policy.whitelist.some(rule=>rule.enabled) &&
        (r.ip_access?.mode !== 'whitelist' || r.ip_access.whitelist.some(rule=>rule.enabled)) &&
        !confirm('此密钥的白名单没有启用条目，将拒绝该密钥的所有请求。确定继续？')) return {cancelled:true};
    const models = modelChoices.filter(({check})=>check.checked).map(({check})=>check.value);
    const expires = value('expires_at');
    const limit = parseKeyTokenLimit(value('token_limit'));
    const result = await api(row ? path('keys',r.id) : '/keys',row ? 'PUT' : 'POST',{
      name:value('name'),models,all_models:$('editor-form').elements.namedItem('all-models').checked,enabled:value('enabled'),
      expires_at:expires ? new Date(expires).toISOString() : null,
      token_limit:limit,ip_access:policy
    });
    return result.key ? {secret:result.key} : result;
  },{actionsAtTop:true});
}
function showSecret(secret) {
  const input = el('input'); input.value = secret; input.readOnly = true;
  const box = el('div',null,'field'); box.append(el('p','请立即复制并妥善保存，此密钥仅显示一次。'),input);
  box.append(button('复制密钥', async () => {
    if (navigator.clipboard && window.isSecureContext) await navigator.clipboard.writeText(secret);
    else { input.select(); if (!document.execCommand('copy')) throw new Error('复制失败，请手动复制'); }
  }));
  editor('下游密钥', [box], null);
  $('editor-form').querySelector('button[type=submit]').hidden = true;
}
function modelWhitelistSummary(key) {
  if (key.all_models) return '所有模型';
  const whitelist = (key.models || []).join(', ') || '—';
  const characters = Array.from(whitelist);
  const limit = 40;
  const suffix = '......';
  return characters.length > limit
    ? characters.slice(0, limit - suffix.length).join('') + suffix
    : whitelist;
}
function listPage(page) {
  const c = state.config;
  if (page === 'channels') {
    const box = panel('渠道列表',button('新增渠道',()=>channelEditor(),'primary'));
    box.append(table(['ID','名称','协议','上游地址','密钥','操作'],c.channels.map(r => {
      const address = el('span',r.base_url,'channel-address');
      address.title = r.base_url;
      const tools = actions(button('发现模型',()=>discoverModels(r)),button('编辑',()=>channelEditor(r)),button('删除',()=>remove('channels',r.id,r.name),'danger'));
      tools.classList.add('channel-actions');
      return [r.id,r.name,protocols[r.protocol] || r.protocol,address,r.api_key_set ? '已设置' : '未设置',tools];
    })));
    return box;
  }
  if (page === 'routes') return routesPage(c);
  const box = panel('密钥列表',button('新增密钥',()=>keyEditor(),'primary'));
  box.append(table(['ID','名称','模型白名单','到期时间','已消耗 / 限额','状态','操作'],c.keys.map(r => {
    const quota = el('span');
    const limit = r.token_limit ? tokenNum(r.token_limit) : null;
    const showQuota = consumed => {
      if (limit == null) quota.textContent = '不限';
      else quota.replaceChildren(consumed == null ? '未知' : tokenNum(consumed), ' / ', limit);
    };
    showQuota(r.tokens_consumed);
    const reset = button('重置额度', async () => {
      if (!confirm(`确定将密钥“${r.name}”已计入额度的 Token 清零？历史用量和请求日志会保留。`)) return;
      reset.disabled = true;
      try {
        await api(path('keys',r.id)+'/reset-quota','POST');
        if (quota.isConnected) {
          showQuota(0);
          notice(`密钥“${r.name}”的额度计数已重置。`);
        }
      } finally {
        reset.disabled = false;
      }
    });
    const rotate = button('轮换',async () => {
      if (!confirm('确定轮换密钥？原密钥将失效。')) return;
      const result = await api(path('keys',r.id)+'/rotate','POST');
      await navigate('keys');
      if (result.key) showSecret(result.key);
    });
    const expired = r.expires_at && Date.parse(r.expires_at) <= Date.now();
    return [r.id,r.name,modelWhitelistSummary(r),r.expires_at ? new Date(r.expires_at).toLocaleString('zh-CN') : '不限',
      quota,expired && r.enabled ? el('span','已到期','pill') : enabled(r.enabled),
      actions(button('编辑',()=>keyEditor(r)),reset,rotate,button('停用',()=>remove('keys',r.id,r.name),'danger'))];
  })));
  return box;
}
function routesPage({channels,models}) {
  const view = state.routes;
  const selected = new Set();
  let deleting = false;
  const add = button('新增模型',()=>routeEditor(),'primary');
  const batch = button('批量删除',deleteSelected,'danger');
  const clear = button('取消所有勾选',()=>{ selected.clear(); syncSelection(); });
  const selectionStatus = el('span',null,'muted');
  selectionStatus.setAttribute('role','status');
  const box = panel('模型列表',actions(selectionStatus,clear,batch,add));
  const search = el('input',null,'route-search');
  search.type = 'search';
  search.placeholder = '搜索公开模型、上游渠道或上游模型…';
  search.setAttribute('aria-label','搜索模型路由');
  search.value = view.query;

  const channelNames = new Map(channels.map(c=>[c.id,c.name]));
  let entries = models.map(route=>{
    const name = channelNames.get(route.channel_id) || route.channel_id;
    const haystack = `${route.id} ${route.channel_id} ${name} ${route.upstream_model}`.toLocaleLowerCase();
    return {route,name,haystack};
  });
  const tableWrap = el('div');
  const pagination = el('div',null,'pagination');
  const summary = el('span',null,'muted');
  summary.setAttribute('role','status');
  const size = select([20,50,100].map(n=>[String(n),`${n} 条/页`]),String(view.size));
  size.setAttribute('aria-label','模型路由每页条数');
  const prev = button('上一页',()=>{ if (!prev.disabled) { view.page--; render(); } });
  const next = button('下一页',()=>{ if (!next.disabled) { view.page++; render(); } });
  pagination.append(summary,size,prev,next);
  box.append(search,tableWrap,pagination);
  let matches = [];
  let pageChecks = [];
  const selectAll = el('input');
  selectAll.type = 'checkbox';
  selectAll.addEventListener('change',()=>{
    for (const {route:{id}} of matches) {
      if (selectAll.checked) selected.add(id); else selected.delete(id);
    }
    syncSelection();
  });

  function syncSelection() {
    for (const {id,input} of pageChecks) {
      input.disabled = deleting;
      input.checked = selected.has(id);
    }
    const checked = matches.reduce((count,{route})=>count + Number(selected.has(route.id)),0);
    selectAll.checked = checked > 0 && checked === matches.length;
    selectAll.indeterminate = checked > 0 && checked < matches.length;
    selectAll.disabled = deleting || matches.length === 0;
    batch.disabled = clear.disabled = deleting || selected.size === 0;
    add.disabled = deleting;
    selectionStatus.textContent = `已勾选 ${num(selected.size)} 条（可跨页）`;
    batch.textContent = deleting ? '正在删除…' : '批量删除';
  }

  async function deleteSelected() {
    if (deleting || !selected.size) return;
    const ids = [...selected];
    if (!confirm(`确定删除已勾选的 ${num(ids.length)} 条模型路由？它们也会从下游密钥的模型白名单中移除。`)) return;
    deleting = true;
    render();
    try {
      await api('/models','DELETE',{ids});
      entries = entries.filter(({route})=>!selected.has(route.id));
      selected.clear();
      if (box.isConnected) notice(`已删除 ${num(ids.length)} 条模型路由`);
    } catch (error) {
      if (box.isConnected) notice(`批量删除失败：${error.message}`,true);
    } finally {
      deleting = false;
      if (box.isConnected) render();
    }
  }

  function render() {
    const query = view.query.trim().toLocaleLowerCase();
    matches = query ? entries.filter(entry=>entry.haystack.includes(query)) : entries;
    selectAll.title = query ? '全选符合搜索条件的模型路由（跨页）' : '全选所有模型路由（跨页）';
    selectAll.setAttribute('aria-label',selectAll.title);
    const pages = Math.ceil(matches.length / view.size);
    view.page = Math.max(1,Math.min(view.page,pages));
    const start = (view.page - 1) * view.size;
    pageChecks = [];
    const rows = matches.slice(start,start + view.size).map(({route:r,name})=>{
      const input = el('input');
      input.type = 'checkbox';
      input.setAttribute('aria-label',`选择模型路由 ${r.id}`);
      input.addEventListener('change',()=>{
        if (input.checked) selected.add(r.id); else selected.delete(r.id);
        syncSelection();
      });
      pageChecks.push({id:r.id,input});
      const edit = button('编辑',()=>routeEditor(r));
      const del = button('删除',()=>remove('models',r.id,r.id),'danger');
      edit.disabled = del.disabled = deleting;
      return [input,r.id,name,r.upstream_model,(r.capabilities || []).join(', '),enabled(r.enabled),actions(edit,del)];
    });
    tableWrap.replaceChildren(table([selectAll,'公开模型','上游渠道','上游模型','能力','状态','操作'],rows));
    syncSelection();
    summary.textContent = pages ? `共 ${num(matches.length)} 条 · 第 ${view.page} / ${pages} 页` : '共 0 条';
    prev.disabled = view.page <= 1;
    next.disabled = view.page >= pages;
  }
  search.addEventListener('input',()=>{ view.query = search.value; view.page = 1; render(); });
  size.addEventListener('change',()=>{ view.size = Number(size.value); view.page = 1; render(); });
  render();
  return box;
}
const reasoningProtocols = {openai_chat:'OpenAI Chat',openai_responses:'OpenAI Responses',anthropic_messages:'Anthropic Messages',gemini:'Gemini'};
function effortLabel(level, protocol) {
  if (protocol === 'gemini') return level === 'disabled' ? '禁用' : String(level).toUpperCase();
  return level === 'disabled' ? '禁用' : String(level);
}
function reasoningPage(data) {
  const view = state.reasoning;
  if (!data.protocols?.length) { const empty=panel('思考等级映射'); empty.append(el('p','后端未提供可用协议。','muted')); return empty; }
  if (!data.protocols.some(p=>p.id===view.source)) view.source=data.protocols[0].id;
  const box=panel('思考等级映射');
  let busy = false;
  const tabs=el('div',null,'actions reasoning-tabs');
  for (const protocol of data.protocols) {
    const tab = button(reasoningProtocols[protocol.id] || protocol.id, () => {
      view.source = protocol.id;
      render();
    });
    tab.dataset.protocol = protocol.id;
    tabs.append(tab);
  }
  const note=el('p','映射结果可能受具体模型能力影响；请以目标模型实际支持情况为准。','muted reasoning-note');
  const scope=el('p','映射对所有跨协议请求生效。同协议保留原始思考等级。','muted reasoning-note');
  const area=el('div'); const footer=actions();
  const save=button('保存',saveChanges,'primary'), reset=button('一键还原默认',resetDefaults,'danger');
  footer.append(save,reset); box.append(tabs,note,scope,area,footer);
  render();
  return box;
  function currentValue(from,to,level) {
    const k=`${from}\\u0000${to}\\u0000${level}`;
    if(view.drafts.has(k)) return view.drafts.get(k);
    return data.overrides?.[from]?.[to]?.[level] ?? '';
  }
  function render() {
    const source=data.protocols.find(p=>p.id===view.source); if(!source)return;
    const targets=data.protocols.filter(p=>p.id!==source.id);
    const supportsLevel = (level, targetId) => level !== 'max' || (source.id !== 'gemini' && targetId !== 'gemini');
    const sourceLevels = (source.source_levels || []).filter(level => supportsLevel(level));
    const rows=sourceLevels.map(level=>[effortLabel(level,source.id),...targets.map(target=>{
      const supported = (target.target_levels || []).filter(level => supportsLevel(level, target.id));
      const value=currentValue(source.id,target.id,level);
      const sel=el('select'); sel.setAttribute('aria-label',`${reasoningProtocols[source.id]||source.id} ${effortLabel(level,source.id)} → ${reasoningProtocols[target.id]||target.id}`);
      const def=data.defaults?.[source.id]?.[target.id]?.[level];
      const fallback = def == null ? '不支持' : effortLabel(supportsLevel(def, target.id) ? def : 'xhigh', target.id);
      const placeholder=el('option',`默认（${fallback}）`); placeholder.value=''; sel.append(placeholder);
      supported.forEach(option=>{const o=el('option',effortLabel(option,target.id));o.value=option;sel.append(o);});
      sel.value=value || '';
      sel.disabled=busy;
      sel.addEventListener('change',()=>{view.drafts.set(`${source.id}\\u0000${target.id}\\u0000${level}`,sel.value); save.disabled=busy||view.drafts.size===0;});
      return sel;
    })]);
    area.replaceChildren(table(['来源思考等级',...targets.map(t=>reasoningProtocols[t.id]||t.id)],rows));
    save.disabled=busy||view.drafts.size===0; reset.disabled=busy;
    tabs.querySelectorAll('button').forEach(tab => {
      const selected = tab.dataset.protocol === source.id;
      tab.classList.toggle('primary', selected);
      tab.setAttribute('aria-pressed', String(selected));
      tab.disabled = busy;
    });
  }
  function setBusy(value){busy=value;render();}
  async function saveChanges(){
    if(busy||!view.drafts.size)return;
    setBusy(true);
    try {
      const overrides=JSON.parse(JSON.stringify(data.overrides||{}));
      for(const [key,val] of view.drafts){const [from,to,level]=key.split('\\u0000');
        if(val===''){if(overrides[from]?.[to]){delete overrides[from][to][level];if(!Object.keys(overrides[from][to]).length)delete overrides[from][to];if(!Object.keys(overrides[from]).length)delete overrides[from];}}
        else {overrides[from]??={};overrides[from][to]??={};overrides[from][to][level]=val;}
      }
      await update('PUT', {overrides}, '思考等级映射已保存');
    } finally {
      if (box.isConnected) setBusy(false);
    }
  }
  async function resetDefaults(){
    if (busy) return;
    setBusy(true);
    try {
      await update('DELETE', undefined, '已还原默认映射');
    } finally {
      if (box.isConnected) setBusy(false);
    }
  }
  async function update(method, payload, message) {
    const generation = state.generation;
    const pending = api('/reasoning-mappings', method, payload).then(result => {
      view.drafts.clear();
      if (generation === state.generation && box.isConnected) {
        box.replaceWith(reasoningPage(result));
        notice(message);
      }
    }).catch(error => {
      if (generation === state.generation && box.isConnected) notice(error.message, true);
    });
    view.pending = pending;
    try {
      await pending;
    } finally {
      view.pending = null;
    }
  }
}
function reasoningBudgetPanel(data) {
  const box = panel('数字预算换算');
  const policy = data.policy;
  const view = state.reasoning;
  const levels = data.levels;
  const levelOptions = levels.map(level => [level,level]);
  const form = el('form');
  const options = el('div',null,'reasoning-budget-options');
  const on = field('budget-enabled','启用预算转换',policy.enabled,{type:'checkbox'});
  const base = field('budget-ratio-min-base','比例提升的最低基础等级',policy.ratio_min_base,{options:levelOptions});
  const autoMode = levels.includes(policy.auto_policy) ? 'fixed' : policy.auto_policy;
  const auto = field('budget-auto-policy','自动预算（-1）',autoMode,{
    options:[['native','交由目标模型处理（native）'],['fixed','映射为固定等级'],['reject','拒绝请求（reject）']]
  });
  const fixed = field('budget-fixed-level','固定等级',autoMode === 'fixed' ? policy.auto_policy : 'medium',{options:levelOptions});
  const autoInput = auto.querySelector('select');
  const syncAuto = () => { fixed.hidden = autoInput.value !== 'fixed'; };
  autoInput.addEventListener('change',syncAuto);
  syncAuto();
  options.append(on,base,auto,fixed);

  const bands = makeRows({
    title:'Token 预算分档', headers:['Token 上限（含）','基础等级'], addLabel:'添加预算档位',
    description:'各档上限必须严格递增。最后一档填 0，表示无上限。',
    entries:policy.bands.map(({max_tokens,level}) => [max_tokens,level]),
    newEntry:['',''], insertBeforeLast:true, numberFirst:true
  });
  const floors = makeRows({
    title:'预算比例下限', headers:['思考等级','最低比例（0 < 比例 < 1）'], addLabel:'添加比例下限',
    description:'预算占最大输出 Token 的比例达到阈值时，可从基础等级向上提升。比例须严格递增。',
    entries:(policy.ratio_floors || []).map(({level,ratio}) => [level,ratio]),
    newEntry:['',''], numberFirst:false
  });

  const submit = el('button','保存预算策略','primary');
  submit.type = 'submit';
  const reset = button('恢复默认预算策略',() => {
    if (confirm('确定恢复默认思考预算策略？')) return update({reset:true},'已恢复默认思考预算策略');
  },'danger');
  const status = el('p',null,'muted reasoning-budget-status');
  status.role = 'status';
  setStatus(data.overridden ? '当前使用自定义预算策略。' : '当前使用默认预算策略。');
  box.append(el('p','正数预算仅在目标为 OpenAI Chat 或 Responses 时换算。Gemini 最高为 xhigh。具体模型支持的等级由上游决定。动态预算策略用于跨协议请求。', 'muted reasoning-note'),form);
  form.append(options,bands.section,floors.section,actions(submit,reset),status);
  form.addEventListener('submit', event => {
    event.preventDefault();
    const bandValues = bands.values();
    const floorValues = floors.values();
    if (bandValues.some(([limit]) => !Number.isSafeInteger(limit))) {
      setStatus('Token 上限超出可编辑的整数范围。',true);
      return;
    }
    update({policy:{
      enabled:on.querySelector('input').checked,
      bands:bandValues.map(([max_tokens,level]) => ({max_tokens,level})),
      ratio_floors:floorValues.map(([level,ratio]) => ({ratio,level})),
      ratio_min_base:base.querySelector('select').value,
      auto_policy:autoInput.value === 'fixed' ? fixed.querySelector('select').value : autoInput.value
    }},'思考预算策略已保存');
  });
  return box;

  function setStatus(text,error=false) {
    status.textContent = text;
    status.classList.toggle('error',error);
    status.classList.toggle('muted',!error);
  }

  async function update(payload,message) {
    if (view.budgetPending) return;
    const controls = [...form.elements].filter(input => !input.disabled);
    controls.forEach(input => { input.disabled = true; });
    setStatus('正在保存…');
    const pending = api('/reasoning-budget','PUT',payload).then(result => {
      if (box.isConnected) {
        const next = reasoningBudgetPanel(result);
        box.replaceWith(next);
        next.querySelector('.reasoning-budget-status').textContent = message;
        next.querySelector('button[type=submit]').focus();
      }
    }).catch(error => {
      if (box.isConnected) setStatus(error.message,true);
    });
    view.budgetPending = pending;
    try {
      await pending;
    } finally {
      view.budgetPending = null;
      controls.forEach(input => { input.disabled = false; });
    }
  }

  function makeRows({title,headers,addLabel,description,entries,newEntry,insertBeforeLast=false,numberFirst}) {
    const section = el('section',null,'reasoning-budget-section');
    const toolbar = el('div',null,'toolbar');
    const area = el('div');
    const rows = entries.map(createRow);
    const add = button(addLabel,() => {
      const row = createRow(newEntry);
      const index = insertBeforeLast && rows.at(-1)?.number.value === '0' ? rows.length-1 : rows.length;
      rows.splice(index,0,row);
      render();
      row.inputs[0].focus();
    });
    toolbar.append(el('h3',title),add);
    section.append(toolbar,el('p',description,'muted reasoning-note'),area);
    render();
    return {section,values:() => rows.map(({inputs}) => inputs.map(input => input.type === 'number' ? input.valueAsNumber : input.value))};

    function createRow(entry) {
      const number = el('input');
      number.type = 'number';
      number.min = '0';
      number.step = numberFirst ? '1' : 'any';
      if (!numberFirst) number.max = '1';
      number.required = true;
      number.value = entry[numberFirst ? 0 : 1];
      const level = select([['','请选择'],...levelOptions],entry[numberFirst ? 1 : 0]);
      level.required = true;
      const inputs = numberFirst ? [number,level] : [level,number];
      const row = {inputs,number};
      row.remove = button('删除',() => {
        const index = rows.indexOf(row);
        rows.splice(index,1);
        render();
        (rows[index]?.remove || rows.at(-1)?.remove || add).focus();
      },'danger');
      return row;
    }
    function render() {
      area.replaceChildren(table([...headers,'操作'],rows.map(({inputs,remove},index) => {
        inputs.forEach((input,column) => input.setAttribute('aria-label',`${title}第 ${index+1} 行 ${headers[column]}`));
        remove.setAttribute('aria-label',`删除${title}第 ${index+1} 行`);
        return [...inputs,remove];
      })));
    }
  }
}
function metric(label,value,formatter=num) {
  const card = el('div',null,'metric');
  const display = el('strong');
  display.append(formatter(value));
  card.append(el('span',label,'muted'),display);
  return card;
}
const unknownUsageModel = '未知模型';
function usageGroups(rows, mode) {
  const currentNames = new Map((state.config?.keys || []).map(key => [key.id,key.name]));
  const keyName = row => currentNames.get(row.key_id) || (row.key_name !== row.key_id && row.key_name) || '未命名密钥';
  if (mode === 'key') return rows.map(row => ({
    id:row.key_id, name:keyName(row), keyID:row.key_id, metrics:row,
    children:(row.models || []).map(model => ({ id:model.model || '', name:model.model || unknownUsageModel, metrics:model }))
  }));

  const models = new Map();
  for (const row of rows) {
    // Legacy key totals may have no model attribution.
    const breakdown = row.models?.length ? row.models : [row];
    for (const metrics of breakdown) {
      const model = metrics.model || '';
      if (!models.has(model)) models.set(model, []);
      models.get(model).push({ name:keyName(row), keyID:row.key_id, metrics });
    }
  }
  return Array.from(models, ([model, children]) => ({
    id:model, name:model || unknownUsageModel, metrics:usageTotals(children.map(child => child.metrics)), children
  }));
}
function usageCards(rows) {
  const cards = el('div',null,'cards');
  const totals = usageTotals(rows);
  cards.append(metric('请求数',totals.requests,groupedInteger),metric('输入 Token',totals.input_tokens,tokenNum),
    metric('缓存命中',totals.cached_input_tokens,tokenNum),
    metric('缓存命中率',cachePercent(totals.cached_input_tokens,totals.cache_eligible_input_tokens),String),
    metric('输出 Token',totals.output_tokens,tokenNum),metric('合计 Token',totals.total_tokens,tokenNum),
    metric('未知用量请求',totals.unknown_requests,groupedInteger));
  return cards;
}
function chartSVG(tag, attrs = {}) {
  const node = document.createElementNS('http://www.w3.org/2000/svg',tag);
  for (const [name,value] of Object.entries(attrs)) node.setAttribute(name,value);
  return node;
}
async function dashboard() {
  const config = state.config;
  const result = await api('/usage?period=today&timeline=1');
  const rows = result.rows || [];
  const wrap = el('div',null,'dashboard');
  wrap.dataset.refreshData = '';
  const hero = el('section',null,'dashboard-hero');
  const intro = el('div',null,'dashboard-intro');
  intro.append(el('p',result.from ? `今日 · ${result.from}` : '今日','dashboard-date'), el('h2','网关运行概况'),
    el('p','查看今日流量与当前配置。','dashboard-summary'), actions(
      button('查看用量',() => openPage('usage')), button('请求日志',() => openPage('logs'))));
  const inventory = el('div',null,'dashboard-inventory');
  inventory.append(metric('上游渠道',config.channels.length),metric('模型路由',config.models.length),
    metric('已启用密钥',config.keys.filter(k=>k.enabled).length));
  hero.append(intro,inventory);
  const charts = el('div',null,'dashboard-charts');
  const trend = usageTrendIndex(result.timeline,rows,config);
  charts.append(usageTrendPanel(trend,'key'),usageTrendPanel(trend,'model'));
  wrap.append(hero,usageCards(rows),charts,...usagePanels(rows));
  return wrap;
}
async function usagePage() {
  const box=panel('用量查询'); const filters=el('div',null,'filters');
  const period=select([['today','今天'],['yesterday','昨天'],['7d','最近 7 天'],['30d','最近 30 天'],['custom','自定义']],state.period);
  period.setAttribute('aria-label','时间范围');
  const from=el('input'); from.type='date'; from.value=state.from; from.setAttribute('aria-label','开始日期');
  const to=el('input'); to.type='date'; to.value=state.to; to.setAttribute('aria-label','结束日期');
  const toggle=()=>{from.hidden=to.hidden=period.value!=='custom';}; period.addEventListener('change',toggle); toggle();
  filters.append(period,from,to,button('查询',()=>{if(period.value==='custom'&&(!from.value||!to.value||from.value>to.value)) throw new Error('请选择有效的起止日期'); state.period=period.value; state.from=from.value; state.to=to.value; return navigate('usage');},'primary')); box.append(filters);
  const query=new URLSearchParams({period:state.period,timeline:'1'}); if(state.period==='custom'){query.set('from',state.from);query.set('to',state.to);}
  const result=await api('/usage?'+query); const rows=result.rows || [];
  const wrap = el('div',null,'usage-view');
  const data = el('div');
  data.dataset.refreshData = '';
  const periodLabel = result.from && result.to ? `${result.from} — ${result.to}` : '';
  const trend = usageTrendIndex(result.timeline,rows,state.config);
  const charts = el('div',null,'dashboard-charts');
  const details = {key:el('div'),model:el('div')};
  const addChart = mode => usageTrendPanel(trend,mode,state.usageTrendFilters[mode],selected => {
    details[mode].replaceChildren(usagePanel(filteredUsageRows(rows,mode,selected),mode,periodLabel));
  });
  charts.append(addChart('key'),addChart('model'));
  data.append(usageCards(rows),charts,details.key,details.model);
  wrap.append(box,data);
  return wrap;
}
function filteredUsageRows(rows,mode,selected) {
  if (selected === null) return rows;
  if (mode === 'model') return rows.filter(row => row.key_id === selected);
  return rows.flatMap(row => {
    const model = row.models?.length ? row.models.find(item => (item.model || '') === selected) : selected === '' ? row : null;
    return model ? [{...model,key_id:row.key_id,key_name:row.key_name,models:[model]}] : [];
  });
}
function usagePanel(rows,mode,periodLabel='') {
  const details = panel(mode === 'key' ? '按密钥统计' : '按模型统计');
  if (periodLabel) details.append(el('p',periodLabel,'muted'));
  const groups = usageGroups(rows,mode).sort((a,b) => a.name.localeCompare(b.name,'zh-CN') || a.id.localeCompare(b.id,'zh-CN'));
  details.append(usageTable(groups,mode,{expanded:state.expandedUsage[mode],showKeyID:false}));
  return details;
}
function usagePanels(rows) {
  return ['key','model'].map(mode => usagePanel(rows,mode));
}
async function logsPage(page, includeFilters=false) {
  const generation = state.generation;
  const exceptions = page === 'upstream-errors';
  const view = state[page];
  const query = new URLSearchParams({limit:view.limit});
  const params = {key_id:view.key, model:view.model, channel:view.channel, before:view.cursors.at(-1)};
  if (exceptions) Object.assign(params, {direction:view.direction, stage:view.stage, upstream_status:view.upstreamStatus});
  for (const [key,value] of Object.entries(params)) if (value) query.set(key,value);
  if (includeFilters) query.set('include_filters','1');
  const result = await api(`/${page}?${query}`);
  if (includeFilters && generation === state.generation) {
    view.models = result.models || [];
    view.channels = result.channels || [];
    view.stages = result.stages || [];
    view.upstreamStatuses = result.upstream_statuses || [];
  }

  const choices = values => values.map(value => [value,value]);
  const box = panel(pages[page][0]);
  box.append(logFilters({
    ...view,
    keys:(state.config?.keys || []).map(k => [k.id,k.name || k.id]),
    models:choices(view.models),
    channels:choices(view.channels),
    directions:exceptions,
    stages:exceptions ? choices(view.stages) : undefined,
    upstreamStatuses:exceptions ? view.upstreamStatuses.map(value => [String(value),upstreamStatusLabel(value)]) : undefined,
    onApply(filters) {
      Object.assign(view, filters, {cursors:['']});
      return navigate(page);
    }
  }));

  const data = el('div');
  data.dataset.refreshData = '';
  const nextCursor = result.next_before || '';
  data.append(el('p',`日志存储：${num(result.bytes)} 字节`,'muted'),logPage({
    rows:result.rows || [],
    exceptions,
    page:view.cursors.length,
    hasPrevious:view.cursors.length > 1,
    hasNext:Boolean(nextCursor),
    onPrevious() {
      view.cursors.pop();
      return navigate(page);
    },
    onNext() {
      view.cursors.push(nextCursor);
      return navigate(page);
    }
  }));
  box.append(data);
  return box;
}
function clearLogs(){
  editor('清理日志',[field('before','清理此时间之前的记录（可选）','',{type:'datetime-local',help:'留空将清理全部请求日志。'})],async()=>{
    const before=value('before'); if(!confirm('确定清理日志？此操作不可撤销。')) throw new Error('已取消清理');
    const query=before ? '?'+new URLSearchParams({before:new Date(before).toISOString()}) : '';
    await api('/logs'+query,'DELETE'); state.logs.cursors=[''];
  });
}
// Key edits are staged locally; preview the canonical address and range until the server saves them.
function previewIPEntry(raw) {
  const parts = raw.split('/');
  const [address,bitsText] = parts;
  const cidr = parts.length === 2;
  if (parts.length > 2 || (cidr && !/^\d+$/.test(bitsText))) return null;
  let value, width;
  try {
    if (/^(?:0|[1-9]\d{0,2})(?:\.(?:0|[1-9]\d{0,2})){3}$/.test(address)) {
      const octets = address.split('.').map(Number);
      if (octets.some(n=>n > 255)) return null;
      value = octets.reduce((sum,n)=>(sum << 8n) | BigInt(n),0n);
      width = 32;
    } else if (address.includes(':') && /^[0-9a-f:.]+$/i.test(address)) {
      const host = new URL(`http://[${address}]/`).hostname.slice(1,-1);
      const [left,right] = host.split('::');
      const start = left ? left.split(':') : [];
      const end = right ? right.split(':') : [];
      const words = right === undefined ? start : [...start,...Array(8-start.length-end.length).fill('0'),...end];
      value = BigInt('0x'+words.map(word=>word.padStart(4,'0')).join(''));
      width = 128;
    } else return null;
  } catch { return null; }
  let bits = cidr ? Number(bitsText) : width;
  if (bits > width) return null;
  if (width === 128 && value >> 32n === 0xffffn && bits >= 96) {
    width = 32;
    bits -= 96;
    value &= 0xffffffffn;
  }
  const format = n => {
    if (width === 32) return [24n,16n,8n,0n].map(shift=>String((n >> shift) & 255n)).join('.');
    const words = n.toString(16).padStart(32,'0').match(/.{4}/g);
    return new URL(`http://[${words.join(':')}]/`).hostname.slice(1,-1);
  };
  const shift = BigInt(width-bits);
  const network = (value >> shift) << shift;
  const host = format(network);
  const identity = `${host}/${bits}`;
  const first = width === 32 && bits <= 30 ? network+1n : network;
  const last = network + (1n << shift) - 1n;
  return {entry:cidr ? identity : host,identity,range:cidr ? `${format(first)} - ${format(last)}` : host};
}
let ipAccessPending;
async function ipAccessPage() {
  const endpoint = '/ip-access';
  const generation = state.generation;
  await ipAccessPending;
  const policy = await api(endpoint);
  return ipAccessEditor(policy,{persist:payload=>{
    const pending = api(endpoint,'PUT',payload);
    ipAccessPending = pending.catch(()=>{});
    const tracked = ipAccessPending;
    return pending.finally(()=>{if (ipAccessPending === tracked) ipAccessPending = undefined;});
  },generation}).node;
}
function ipAccessEditor(initialPolicy,{persist,generation}={}) {
  let policy = initialPolicy;
  const isKey = !persist;
  const modes = [ ['off','关闭'], ['blacklist','黑名单'], ['whitelist','白名单'] ];
  const lists = ['blacklist','whitelist'];
  const labels = Object.fromEntries(modes);
  let page = 1;
  const pageSize = 20;
  let busy = false;
  let editing = null;
  const box = panel(isKey ? '密钥 IP 黑白名单' : '全局 IP 黑白名单');
  const modeField = field('ip_mode','工作模式',policy.mode,{options:modes,
    help:isKey ? '开启后以此密钥的规则为准；关闭时沿用全局规则。修改随密钥一起保存。' : ''});
  const mode = modeField.querySelector('select');
  const whitelistWarning = el('p',isKey ? '白名单没有启用条目：此密钥的请求都会被拒绝。' : '当前白名单没有启用条目：所有未启用独立 IP 规则的密钥都会被拒绝。','error ip-rule-note');
  whitelistWarning.setAttribute('role','status');
  const activeList = el('div');
  const search = el('input',null,'route-search');
  search.type = 'search'; search.placeholder = '搜索 IP 地址或 CIDR…';
  search.setAttribute('aria-label','搜索 IP 地址或 CIDR');
  if (isKey) search.addEventListener('keydown',event=>{if (event.key === 'Enter' && !event.isComposing) event.preventDefault();});
  search.addEventListener('input',()=>{page=1;render();});
  const add = button('新增条目',()=>openEditor(),'primary');
  const summary = el('span',null,'muted');
  summary.setAttribute('role','status');
  const controls = actions(add,summary);
  controls.classList.add('ip-rule-controls');
  const form = el(isKey ? 'div' : 'form',null,'ip-rule-editor');
  const inputField = field('ip_entry','IP 地址 / CIDR','',{required:!isKey,placeholder:'192.168.0.2 或 192.168.0.0/24'});
  const input = inputField.querySelector('input');
  input.spellcheck = false;
  const submit = button('保存条目',()=>applyEntry(),'primary');
  const cancel = button('取消',closeEditor);
  const entryError = el('p',null,'error'); entryError.setAttribute('role','alert');
  form.append(inputField,entryError,actions(cancel,submit));
  const results = el('div');
  const pager = el('div',null,'pagination');
  const pageLabel = el('span',null,'muted');
  const prev = button('上一页',()=>{page--;render();});
  const next = button('下一页',()=>{page++;render();});
  pager.append(pageLabel,prev,next);
  activeList.append(whitelistWarning,controls,form,search,results,pager,
    el('p','IPv4 CIDR（/0 至 /30）的显示范围从网络地址的下一地址开始，包含最后一个地址；实际匹配按完整 CIDR。','muted ip-rule-note'));
  if (!isKey) activeList.append(el('p','只限制下游 API，不影响管理后台。按直连 IP 判断；通过反向代理访问时匹配的是代理 IP。','muted ip-rule-note'));
  box.append(modeField,activeList);

  function openEditor(rule = null) {
    editing = {entry:rule?.entry ?? null};
    input.value = rule?.entry ?? '';
    entryError.textContent = '';
    render();
    input.focus();
  }
  function closeEditor() {
    editing = null;
    render();
  }
  function payload(draft = policy) {
    const output = {mode:draft.mode};
    for (const id of lists) output[id] = draft[id].map(({entry,enabled})=>({entry,enabled}));
    return output;
  }
  async function save(draft) {
    if (busy) return false;
    if (isKey) {
      policy = draft;
      render();
      return true;
    }
    if (draft.mode === 'whitelist' && !draft.whitelist.some(row=>row.enabled) &&
        (policy.mode !== 'whitelist' || policy.whitelist.some(row=>row.enabled)) &&
        !confirm('全局白名单没有启用条目，将拒绝所有未启用独立 IP 规则的密钥。确定继续？')) {
      render();
      return false;
    }
    busy = true;
    render();
    try {
      policy = await persist(payload(draft));
      if (generation === state.generation) notice('全局 IP 规则已保存');
      return true;
    } catch (error) {
      if (generation === state.generation) notice(error.message,true);
      return false;
    } finally {
      busy = false;
      if (generation === state.generation) render();
    }
  }
  mode.addEventListener('change',async()=>{
    const newMode = mode.value;
    if (newMode !== policy.mode && await save({...policy,mode:newMode})) {
      page = 1;
      search.value = '';
      closeEditor();
    }
  });
  if (isKey) input.addEventListener('keydown',event=>{
    if (event.key === 'Enter' && !event.isComposing) {event.preventDefault();applyEntry();}
  });
  else form.addEventListener('submit',event=>{event.preventDefault();applyEntry();});
  async function applyEntry() {
    const list = policy.mode;
    if (!editing || busy || list === 'off') return;
    const entry = input.value.trim();
    const target = editing.entry;
    let preview = {entry};
    if (isKey) {
      preview = previewIPEntry(entry);
      if (!preview) {entryError.textContent = '请输入有效的 IPv4、IPv6 或 CIDR。';return;}
      const existing = policy[list].find(row=>row.entry !== target && previewIPEntry(row.entry)?.identity === preview.identity);
      if (existing) {entryError.textContent = '当前名单已包含这条规则。';return;}
    } else if (!entry) {entryError.textContent = '请输入 IP 地址或 CIDR。';return;}
    const rows = target === null ? [...policy[list],{...preview,enabled:true}] :
      policy[list].map(row=>row.entry === target ? {...row,...preview} : row);
    if (await save({...policy,[list]:rows})) closeEditor();
  }
  function toggleEntries(list,entries,checked) {
    const selected = new Set(entries);
    return save({...policy,[list]:policy[list].map(row=>selected.has(row.entry) ? {...row,enabled:checked} : row)});
  }
  function render() {
    mode.value = policy.mode;
    whitelistWarning.hidden = policy.mode !== 'whitelist' || policy.whitelist.some(row=>row.enabled);
    mode.disabled = add.disabled = input.disabled = submit.disabled = cancel.disabled = busy;
    form.hidden = !editing;
    const list = policy.mode;
    activeList.hidden = list === 'off';
    if (activeList.hidden) return;
    const query = search.value.trim().toLowerCase();
    const rows = policy[list];
    const matches = rows.filter(row=>row.entry.toLowerCase().includes(query));
    const pages = Math.max(1,Math.ceil(matches.length / pageSize));
    page = Math.max(1,Math.min(page,pages));
    const first = (page - 1) * pageSize;
    const checked = matches.filter(row=>row.enabled).length;
    const all = el('input'); all.type = 'checkbox';
    all.checked = matches.length > 0 && checked === matches.length;
    all.indeterminate = checked > 0 && checked < matches.length;
    all.disabled = busy || !matches.length;
    all.title = query ? '启用或停用所有搜索结果（含其他页）' : '启用或停用当前名单全部条目';
    all.setAttribute('aria-label',all.title);
    all.addEventListener('change',()=>toggleEntries(list,matches.map(row=>row.entry),all.checked));
    const allLabel = el('label',null,'ip-rule-check'); allLabel.append(all,el('span','启用'));
    results.replaceChildren(table([allLabel,'IP 地址 / CIDR','IP 地址范围','操作'],matches.slice(first,first + pageSize).map(row=>{
      const check = el('input'); check.type = 'checkbox'; check.checked = row.enabled; check.disabled = busy;
      check.setAttribute('aria-label',`启用 ${row.entry}`);
      check.addEventListener('change',()=>toggleEntries(list,[row.entry],check.checked));
      const edit = button('编辑',()=>openEditor(row));
      const remove = button('删除',async()=>{
        if (!confirm(`从${labels[list]}删除「${row.entry}」？`)) return;
        if (await save({...policy,[list]:rows.filter(item=>item.entry !== row.entry)}) && editing?.entry === row.entry) closeEditor();
      },'danger');
      edit.disabled = remove.disabled = busy;
      return [check,row.entry,row.range,actions(edit,remove)];
    })));
    summary.textContent = `已启用 ${num(rows.filter(row=>row.enabled).length)} / ${num(rows.length)} 条`;
    pager.hidden = !matches.length;
    pageLabel.textContent = `${num(matches.length)} 条 · 第 ${page} / ${pages} 页`;
    prev.disabled = page <= 1;
    next.disabled = page >= pages;
  }
  render();
  return {node:box,payload:()=>{
    if (editing) {
      input.focus();
      throw new Error('请先保存或取消正在编辑的 IP 条目。');
    }
    return payload();
  }};
}
function linkInNewTab(href, label) {
  const link = el('a', label);
  link.href = href;
  link.target = '_blank';
  link.rel = 'noopener noreferrer';
  return link;
}
function buttonInNewTab(href, label) {
  const control = el('button', label);
  control.type = 'button';
  control.addEventListener('click', () => window.open(href, '_blank', 'noopener,noreferrer'));
  return control;
}
function logExportControl(page, label, createControl = linkInNewTab) {
  return createControl(`/api/admin/${page}/export`, label);
}
function logAnalysisControl(exceptions = false, label = '离线分析', createControl = linkInNewTab) {
  const href = exceptions ? '/analysis.html?view=upstream-errors' : '/analysis.html';
  return createControl(href, label);
}
function concurrencySettings() {
  const box = panel('请求并发');
  const form = el('form');
  const control = field('max_concurrent_requests', '全局并发数', state.config.max_concurrent_requests, {
    required: true, help: '0 表示不限。降低并发数不会中断正在处理的请求。'
  });
  const input = control.querySelector('input');
  input.inputMode = 'numeric';
  input.pattern = '[0-9]+';
  const save = el('button', '保存并发设置', 'primary');
  save.type = 'submit';
  form.append(control, save);
  form.addEventListener('submit', async event => {
    event.preventDefault();
    save.disabled = true;
    try {
      const result = await api('/concurrency', 'PUT', {max_concurrent_requests: input.value});
      state.config.max_concurrent_requests = result.max_concurrent_requests;
      input.value = result.max_concurrent_requests;
      notice('并发设置已保存');
    } catch (error) {
      notice(error.message, true);
    } finally {
      save.disabled = false;
    }
  });
  box.append(form);
  return box;
}

function settingsPage(){
  const box=panel('自动清理'); const f=el('form'); const r=state.config.retention || {};
  const managedHint = '此项由 LuCI 或服务启动参数管理。';
  const sizeHint = '输入字节数，或加 K、M、G 后缀（不区分大小写），例如 8M。';
  f.append(
    field('max_age_days', '日志明细保留天数', r.max_age_days || '', {
      type: 'number', min: 0, readOnly: r.age_managed,
      placeholder: r.age_managed ? '' : '填写 1 到 365，留空或填 0 关闭按天数清理。',
      help: r.age_managed ? `${r.max_age_days ? '' : '已关闭按天数清理。'}${managedHint}` : ''
    }),
    field('max_bytes', '请求日志存储上限', r.max_bytes, {
      required: true, readOnly: r.size_managed,
      help: r.size_managed ? managedHint : sizeHint
    }),
    field('upstream_error_log_max_bytes', '异常日志存储上限', r.upstream_error_log_max_bytes, {
      required: true, help: sizeHint
    })
  );
  if (!r.age_managed && f.elements.namedItem('max_age_days')) f.elements.namedItem('max_age_days').max = 365;
  const submit = el('button', '保存设置', 'primary');
  submit.type = 'submit';
  f.append(submit);
  f.addEventListener('submit', async e => {
    e.preventDefault();
    submit.disabled = true;
    try {
      const payload = {};
      if (!r.age_managed) payload.max_age_days = f.elements.namedItem('max_age_days').value || null;
      if (!r.size_managed) payload.max_bytes = f.elements.namedItem('max_bytes').value.trim();
      payload.upstream_error_log_max_bytes = f.elements.namedItem('upstream_error_log_max_bytes').value.trim();
      await api('/retention', 'PUT', payload);
      await navigate('settings');
      notice('设置已保存');
    } catch (e) {
      notice(e.message, true);
    } finally {
      submit.disabled = false;
    }
  });
  box.append(f);
  const usage=panel('用量数据');
  usage.append(button('清除全部用量数据',async()=>{
    if(!confirm('确定清除全部用量统计数据？此操作不可撤销，且不会清理请求日志。')) return;
    const result=await api('/usage','DELETE',{});
    state.expandedUsage.key.clear();
    state.expandedUsage.model.clear();
    await navigate('settings');
    notice(`已清除 ${num(result.deleted || 0)} 条用量记录`);
  },'danger'));
  const logs = panel('请求日志');
  logs.append(button('清理日志', clearLogs, 'danger'));
  const tools = panel('日志导出与分析');
  const logActions = el('div', null, 'log-tools-grid');
  logActions.append(
    logExportControl('logs', '导出请求日志', buttonInNewTab),
    logAnalysisControl(false, '请求日志离线分析', buttonInNewTab),
    logExportControl('upstream-errors', '导出异常日志', buttonInNewTab),
    logAnalysisControl(true, '异常日志离线分析', buttonInNewTab)
  );
  tools.append(logActions);
  const wrap = el('div');
  wrap.append(concurrencySettings(), box, usage, logs, tools);
  return wrap;
}
function circuitHistoryTable(events) {
  const date = value => value ? new Date(value).toLocaleString('zh-CN') : '—';
  return table(['渠道', '熔断时间', '冷却结束', '触发原因', '请求数', '拦截数', '兜底模型及请求数'], (events || []).map(event => {
    const routed = el('div', null, 'circuit-model-counts');
    const counts = Object.entries(event.routed_models || {}).sort(([a], [b]) => a.localeCompare(b));
    for (const [id, count] of counts) routed.append(el('div', `${id}：${num(count)}`));
    return [event.channel || event.channel_id, date(event.opened_at), date(event.open_until), event.trigger,
      num(event.requests), num(event.blocked), counts.length ? routed : '—'];
  }));
}

function circuitBreakerPage({policy, history}) {
  const settings = panel('熔断策略');
  const form = el('form', null, 'circuit-policy');
  const fields = el('div', null, 'circuit-fields');
  fields.append(
    field('failure_threshold', '连续失败阈值', policy.failure_threshold, {type:'number', min:1, required:true}),
    field('cooldown_seconds', '冷却时间（秒）', policy.cooldown_seconds, {type:'number', min:1, required:true})
  );
  const fallbackHeading = el('h3', '兜底模型（按优先顺序）');
  const description = el('p', '配置兜底模型即表示管理员明确授权：原路由通过密钥白名单校验后，熔断期间的后续请求可按顺序改用这些模型，无需单独校验兜底模型的密钥白名单。兜底模型必须启用且支持请求所需能力。已经失败的请求不会重试或重放。', 'muted');
  const models = state.config.models;
  const selected = [...(policy.fallback_models || [])];
  const list = el('ol', null, 'circuit-fallback-list');
  const empty = el('p', '未配置兜底模型', 'muted');
  const choose = select([], '');
  choose.setAttribute('aria-label', '选择要添加的兜底模型');
  const addRow = el('div', null, 'circuit-add');
  const add = button('添加', () => {
    if (!choose.value) return;
    selected.push(choose.value);
    renderFallbacks();
    (choose.disabled ? submit : choose).focus();
  });
  const submit = el('button', '保存策略', 'primary');
  submit.type = 'submit';
  const updateAdd = () => { add.disabled = !choose.value; };
  choose.addEventListener('change', updateAdd);
  addRow.append(choose, add);

  function renderFallbacks(focusIndex, actionIndex) {
    list.replaceChildren(...selected.map((id, index) => {
      const model = models.find(entry => entry.id === id);
      const row = el('li');
      const label = model?.enabled ? id : `${id}（${model ? '已停用' : '不存在'}）`;
      const controls = [button('↑', () => move(index, -1)), button('↓', () => move(index, 1)), button('移除', () => {
        selected.splice(index, 1);
        renderFallbacks(Math.min(index, selected.length - 1), 2);
      }, 'danger')];
      controls[0].disabled = index === 0;
      controls[1].disabled = index === selected.length - 1;
      ['上移', '下移', '移除'].forEach((verb, i) => {
        controls[i].title = verb;
        controls[i].setAttribute('aria-label', `${verb} ${id}`);
      });
      const content = el('div', null, 'circuit-fallback-row');
      content.append(el('span', label), actions(...controls));
      row.append(content);
      return row;
    }));
    empty.hidden = selected.length !== 0;
    const options = models.filter(model => model.enabled && !selected.includes(model.id));
    const picker = select([['', options.length ? '选择启用的模型' : '没有可添加的模型'], ...options.map(model => [model.id, model.id])], '');
    choose.replaceChildren(...Array.from(picker.options));
    choose.value = '';
    choose.disabled = !options.length;
    updateAdd();
    if (focusIndex !== undefined) {
      const target = list.children[focusIndex]?.querySelectorAll('button')[actionIndex];
      (target && !target.disabled ? target : list.children[focusIndex]?.querySelector('button:not(:disabled)') || (choose.disabled ? submit : choose)).focus();
    }
  }
  function move(index, offset) {
    const next = index + offset;
    [selected[index], selected[next]] = [selected[next], selected[index]];
    renderFallbacks(next, offset < 0 ? 0 : 1);
  }

  const historyPanel = panel('熔断历史');
  const historyBody = el('div');
  historyBody.id = 'circuit-history';
  historyBody.append(circuitHistoryTable(history));
  historyPanel.append(historyBody);
  form.addEventListener('submit', async event => {
    event.preventDefault();
    const generation = state.generation;
    const payload = {
      failure_threshold: form.elements.namedItem('failure_threshold').valueAsNumber,
      cooldown_seconds: form.elements.namedItem('cooldown_seconds').valueAsNumber,
      fallback_models: [...selected]
    };
    submit.disabled = true;
    try {
      await api('/circuit-breaker', 'PUT', payload);
      if (generation !== state.generation) return;
      notice('策略已保存');
      await refreshCircuitHistory();
    } catch (error) {
      if (generation === state.generation) notice(error.message, true);
    } finally {
      submit.disabled = false;
    }
  });
  renderFallbacks();
  form.append(fields, fallbackHeading, description, empty, list, addRow, submit);
  settings.append(form);
  const view = el('div');
  view.append(settings, historyPanel);
  return view;
}

function secretVaultPage(settings, keys) {
  const view = el('div');
  const current = () => view.isConnected;
  const globalPanel = panel('全局设置');
  const globalForm = el('form');
  const toggle = field('vault-enabled','启用会话密钥保险库',settings.enabled,{type:'checkbox'});
  const days = field('vault-days','保留天数',settings.days,{type:'number',min:1,required:true});
  days.querySelector('input').max = '3650';
  const globalSave = el('button','保存全局设置','primary');
  globalSave.type = 'submit';
  const promptBox = field('vault-prompt','脱敏后注入的提示词',settings.prompt,{textarea:true,required:true,help:'只在请求包含有效凭证引用时注入。提示词只指导模型，不能授予工具权限；不要在此填写真实凭证。'});
  const promptInput = promptBox.querySelector('textarea');
  promptInput.rows = 9;
  const restorePrompt = button('恢复默认提示词',async () => {
    if (restorePrompt.disabled || !confirm('确定恢复并保存默认提示词？当前自定义内容和未保存的提示词修改将被替换，其他设置不受影响。')) return;
    saving = true;
    updateControls();
    try {
      settings = await api('/secret-vault','PUT',{restore_prompt:true});
      if (current()) { promptInput.value = settings.prompt; notice('已恢复默认提示词'); }
    } catch (e) { if (current()) notice(e.message,true); }
    finally { saving = false; updateControls(); }
  });
  globalForm.append(toggle,days,el('p','全局关闭时，即使某个 Key 设为开启，保险库也不会为其生效。','muted'),promptBox,actions(globalSave,restorePrompt));
  globalPanel.append(globalForm);

  const entriesPanel = panel('按下游 Key 查看记录');
  const keyLabels = new Map(keys.map(key => [key.id,`${key.name || key.id} (${key.id})`]));
  const selector = field('vault-key','下游 Key','',{options:[['','全部下游 Key'], ...keyLabels]});
  const key = selector.querySelector('select');
  const modeField = field('vault-mode','保险库模式','inherit',{options:[['inherit','继承全局设置'],['on','开启'],['off','关闭']]});
  const mode = modeField.querySelector('select');
  const effective = el('p',null,'muted');
  const entries = el('div');
  let request;
  let loading = false;
  let deleting = false;
  let saving = false;
  let count = 0;
  const configuredMode = id => Object.hasOwn(settings.modes, id) ? settings.modes[id] : 'inherit';
  const selectedLabel = () => key.selectedOptions[0].textContent;
  const modeSave = button('保存 Key 模式',async () => {
    const id = key.value;
    if (!id || modeSave.disabled) return;
    saving = true;
    updateControls();
    try {
      settings = await api('/secret-vault','PUT',{key_id:id,mode:mode.value});
      if (current()) { updateEffective(); notice('Key 模式已保存'); }
    } catch (e) { if (current()) notice(e.message,true); }
    finally { saving = false; updateControls(); }
  });
  const clear = button('清空此 Key 的记录',async () => {
    if (!key.value || clear.disabled || !confirm(`确定清空「${selectedLabel()}」的所有占位符记录？此操作不可撤销。`)) return;
    await removeEntry(key.value,{clear:true});
  },'danger');
  const keyActions = actions(modeSave,clear);
  entriesPanel.append(selector,modeField,effective,keyActions,
    el('p','只显示脱敏原值和完整占位符，每个 Key 最多列出 256 条。删除后，相应占位符无法再用于还原。','muted'), entries);
  const toolPanel = panel('Agent 工具授权');
  const toolRows = el('div');
  const addGrant = button('添加工具授权',() => editGrant());
  toolPanel.append(
    el('p','在 Agent 的 MCP 客户端配置 Streamable HTTP 地址：网关 API 基址加 /v1/vault/mcp。使用同一个下游 Key 的 Bearer 认证，不要把它写进提示词。','muted'),
    el('p','每条授权绑定一个已有凭证引用和一个固定 HTTPS GET 端点。只添加可信的、明确用于只读检查的目标；工具只返回 HTTP 状态。','muted'),
    addGrant,toolRows
  );
  const grantFields = old => [
    field('grant-key','下游 Key',old?.key_id || '',{required:true,options:[['','请选择'], ...keyLabels]}),
    field('grant-name','MCP 工具名称',old?.name,{required:true,placeholder:'check_service',help:'以小写英文字母开头，仅允许小写字母、数字和下划线，最多 48 个字符。'}),
    field('grant-token','凭证引用',old?.credential_ref,{required:true,help:'从下方记录复制完整占位符，不要填写真实凭证。'}),
    field('grant-url','固定 HTTPS GET 地址',old?.url,{required:true,type:'url',placeholder:'https://api.example.com/status',help:'真实凭证将作为 Bearer 认证发送给此信任端点。禁止查询参数、片段和跳转。'})
  ];
  const renderGrants = () => toolRows.replaceChildren(table(['工具','下游 Key','固定地址','操作'],(settings.tool_grants || []).map((grant,index) => [
    grant.name,keyLabels.get(grant.key_id) || grant.key_id,el('code',grant.url),actions(
      button('编辑',() => editGrant(index)),
      button('撤销',async () => {
        if (saving || deleting || !confirm(`确定撤销工具「${grant.name}」的此条授权？`)) return;
        await saveGrants((settings.tool_grants || []).filter(item => item.key_id !== grant.key_id || item.name !== grant.name));
      },'danger')
    )
  ])));
  async function saveGrants(grants) {
    saving = true;
    updateControls();
    try {
      settings = await api('/secret-vault','PUT',{tool_grants:grants});
      if (current()) { renderGrants(); notice('工具授权已保存'); }
    } finally { saving = false; updateControls(); }
  }
  function editGrant(index) {
    if (saving || deleting) return;
    editor(index === undefined ? '添加工具授权' : '编辑工具授权',grantFields(settings.tool_grants?.[index]),async () => {
      const grants = [...(settings.tool_grants || [])];
      grants[index ?? grants.length] = {key_id:value('grant-key'), name:value('grant-name').trim(), credential_ref:value('grant-token').trim(), url:value('grant-url').trim()};
      await saveGrants(grants);
    });
  }
  renderGrants();
  view.append(globalPanel, toolPanel, entriesPanel);

  function updateEffective() {
    effective.textContent = !key.value ? '' : `当前生效状态：${settings.enabled && configuredMode(key.value) !== 'off' ? '开启' : '关闭'}`;
  }
  function updateControls() {
    key.disabled = deleting || saving;
    mode.disabled = !key.value || key.disabled;
    modeSave.disabled = mode.disabled;
    globalSave.disabled = restorePrompt.disabled = addGrant.disabled = saving || deleting;
    promptInput.disabled = saving || deleting;
    clear.disabled = mode.disabled || loading || count === 0;
  }
  function renderMode() {
    modeField.hidden = effective.hidden = keyActions.hidden = !key.value;
    mode.value = configuredMode(key.value);
    updateControls();
    updateEffective();
  }
  async function loadEntries() {
    request?.abort();
    const id = key.value;
    count = 0;
    loading = true;
    updateControls();
    entries.replaceChildren(el('p','正在读取记录…','muted'));
    const controller = request = new AbortController();
    const query = id ? `?${new URLSearchParams({key_id:id})}` : '';
    try {
      const result = await api(`/secret-vault/entries${query}`,'GET',undefined,controller.signal);
      if (request !== controller || !current()) return;
      count = result.entries.length;
      const formatTime = timestamp => timestamp ? new Date(timestamp).toLocaleString('zh-CN') : '—';
      entries.replaceChildren(table(['下游 Key','脱敏原值','完整占位符','最后使用','过期时间','操作'], result.entries.map(row => {
        const label = keyLabels.get(row.key_id) || row.key_id;
        return [label,row.mask,el('code',row.token),formatTime(row.last_used_at),formatTime(row.expires_at),
          button('删除',async () => {
            if (deleting || saving || request !== controller || !confirm(`确定删除「${label}」的这条占位符记录？此操作不可撤销。`)) return;
            await removeEntry(row.key_id,{token:row.token});
          },'danger')];
      })));
    } catch (e) {
      if (request === controller && current()) entries.replaceChildren(el('p',e.message,'error'));
    } finally {
      if (request === controller) { loading = false; updateControls(); }
    }
  }
  async function removeEntry(id,action) {
    deleting = true;
    updateControls();
    try {
      await api('/secret-vault/entries','DELETE',{key_id:id,...action});
      if (current()) { notice(action.clear ? '此 Key 的记录已清空' : '记录已删除'); await loadEntries(); }
    } catch (e) { if (current()) notice(e.message,true); }
    finally { deleting = false; updateControls(); }
  }
  globalForm.addEventListener('submit',async event => {
    event.preventDefault();
    if (globalSave.disabled) return;
    saving = true;
    updateControls();
    try {
      const payload = {enabled:toggle.querySelector('input').checked,days:days.querySelector('input').valueAsNumber};
      if (promptInput.value !== settings.prompt) payload.prompt = promptInput.value;
      settings = await api('/secret-vault','PUT',payload);
      if (current()) { promptInput.value = settings.prompt; renderGrants(); updateEffective(); notice('全局设置已保存'); await loadEntries(); }
    } catch (e) { if (current()) notice(e.message,true); }
    finally { saving = false; updateControls(); }
  });
  key.addEventListener('change',() => { renderMode(); void loadEntries(); });
  renderMode();
  void loadEntries();
  return view;
}

let circuitHistoryPending = false;
async function refreshCircuitHistory() {
  const historyBody = $('circuit-history');
  if (!historyBody || circuitHistoryPending) return;
  circuitHistoryPending = true;
  try {
    const {history} = await api('/circuit-breaker');
    if (!historyBody.isConnected) return;
    const next = circuitHistoryTable(history);
    const scrollLeft = historyBody.firstElementChild.scrollLeft;
    historyBody.replaceChildren(next);
    next.scrollLeft = scrollLeft;
  } catch (error) {
    if (historyBody.isConnected) notice(error.message, true);
  } finally {
    circuitHistoryPending = false;
  }
}

async function refreshData() {
  const page = state.page;
  const generation = state.generation;
  const content = $('content');
  try {
    const view = await (page === 'dashboard' ? dashboard() : page === 'usage' ? usagePage() : logsPage(page));
    if (generation !== state.generation || !canAutoRefresh()) return;
    const current = content.querySelector('[data-refresh-data]');
    const next = view.matches('[data-refresh-data]') ? view : view.querySelector('[data-refresh-data]');
    if (!current || !next) return;
    const scrollPositions = Array.from(current.querySelectorAll('.table-wrap'), table => table.scrollLeft);
    current.replaceWith(next);
    next.querySelectorAll('.table-wrap').forEach((table, index) => { table.scrollLeft = scrollPositions[index] || 0; });
  } catch (error) {
    if (generation === state.generation) notice(error.message, true);
  }
}

function finishNavigation() {
  navigating = false;
  $('content').removeAttribute('aria-busy');
  $('refresh').removeAttribute('aria-disabled');
}
function openPage(page) {
  if (state.page === page) return;
  const loading = navigate(page);
  $('page-title').focus();
  return loading;
}
async function navigate(page,{refreshLogFilters=false}={}){
  navigating = true;
  if (!Object.hasOwn(pages,page)) page='dashboard';
  const isLogPage = page === 'logs' || page === 'upstream-errors';
  const includeLogFilters = isLogPage && (refreshLogFilters || state.page !== page);
  state.page=page; sessionStorage.setItem('admin-page',page);
  const generation=++state.generation; notice();
  hideBubble();
  $('page-title').textContent=pages[page][0]; $('page-subtitle').textContent=pages[page][1];
  $('nav').querySelectorAll('button[data-page]').forEach(b=>{
    const current = b.dataset.page === page;
    b.classList.toggle('active',current);
    if (current) {
      b.setAttribute('aria-current','page');
      $('page-section').textContent = b.closest('.nav-group').querySelector('.nav-label').textContent;
    } else b.removeAttribute('aria-current');
  });
  $('refresh').setAttribute('aria-disabled','true');
  $('content').setAttribute('aria-busy','true');
  $('content').replaceChildren(el('p','正在加载…','panel page-loading'));
  try {
    if (page === 'ip-access') {
      const node = await ipAccessPage();
      if (generation === state.generation) $('content').replaceChildren(node);
      return;
    }
    const config=await api('/config'); if(generation!==state.generation)return;
    state.config={...config,channels:config.channels || [],models:config.models || [],keys:config.keys || []};
    if (page === 'secret-vault') {
      const settings = await api('/secret-vault');
      if (generation === state.generation) $('content').replaceChildren(secretVaultPage(settings, state.config.keys));
      return;
    }
    if (page === 'circuit-breaker') {
      const data = await api('/circuit-breaker');
      if (generation === state.generation) $('content').replaceChildren(circuitBreakerPage(data));
      return;
    }
    if (page === 'reasoning') {
      await Promise.all([state.reasoning.pending, state.reasoning.budgetPending]);
      if (generation !== state.generation) return;
      const [mappings, budget] = await Promise.all([api('/reasoning-mappings'), api('/reasoning-budget')]);
      if (generation === state.generation) $('content').replaceChildren(reasoningPage(mappings), reasoningBudgetPanel(budget));
      return;
    }
    const node=await (page==='dashboard'?dashboard():page==='usage'?usagePage():isLogPage?logsPage(page,includeLogFilters):page==='settings'?settingsPage():listPage(page));
    if(generation===state.generation)$('content').replaceChildren(node);
  } catch(e){if(generation===state.generation){$('content').replaceChildren();notice(e.message,true);}}
  finally { if (generation === state.generation) finishNavigation(); }
}
$('login-form').addEventListener('submit',async e=>{e.preventDefault();const b=e.currentTarget.querySelector('button');b.disabled=true;$('login-error').textContent='';try{await api('/login','POST',{password:$('password').value});showApp();}catch(e){$('login-error').textContent=e.message;}finally{b.disabled=false;}});
$('logout').addEventListener('click',async()=>{try{await api('/logout','POST');showLogin();}catch(e){notice(e.message,true);}});
const mobileNav = window.matchMedia('(max-width:767px)');
const navToggle = $('nav-toggle');
const sidebarMenu = $('sidebar-menu');
const navBackdrop = $('nav-backdrop');
const isMenuOpen = () => navToggle.getAttribute('aria-expanded') === 'true';
function setMenuOpen(open, restoreFocus=false) {
  const expanded = open && mobileNav.matches;
  navToggle.setAttribute('aria-expanded', String(expanded));
  sidebarMenu.classList.toggle('is-open',expanded);
  navBackdrop.hidden = !expanded;
  for (const region of document.querySelectorAll('#workspace-main,.console-footer')) region.inert = expanded;
  if (expanded) sidebarMenu.querySelector('[aria-current=page]')?.focus();
  else if (restoreFocus && mobileNav.matches) navToggle.focus();
}
navToggle.addEventListener('click', () => setMenuOpen(!isMenuOpen()));
$('app').addEventListener('click', e => {
  const shortcut = e.target.closest('[data-open-page]');
  if (!shortcut) return;
  if (shortcut.dataset.openPage === state.page) $('page-title').focus();
  else void openPage(shortcut.dataset.openPage);
});
navBackdrop.addEventListener('click', () => setMenuOpen(false, true));
mobileNav.addEventListener('change', () => setMenuOpen(false, sidebarMenu.contains(document.activeElement)));
document.addEventListener('keydown', e => {
  if (e.key !== 'Escape' || !isMenuOpen()) return;
  e.preventDefault();
  setMenuOpen(false, true);
});
document.addEventListener('focusin', e => {
  if (isMenuOpen() && e.target !== navToggle && !sidebarMenu.contains(e.target)) setMenuOpen(false);
});
$('nav').addEventListener('click', e => {
  const b = e.target.closest('button[data-page]');
  if (!b) return;
  if (isMenuOpen()) setMenuOpen(false, state.page === b.dataset.page);
  void openPage(b.dataset.page);
});
$('refresh').addEventListener('click',() => {
  if (navigating) return;
  if (state.page === 'circuit-breaker' && $('circuit-history')) void refreshCircuitHistory();
  else void navigate(state.page,{refreshLogFilters:true});
});
$('close-editor').addEventListener('click',()=>$('editor').close()); $('cancel-editor').addEventListener('click',()=>$('editor').close());
$('editor').addEventListener('close',()=>{$('editor-fields').replaceChildren();$('editor-form').querySelector('button[type=submit]').hidden=false;saveEditor=null;});
$('editor-form').addEventListener('submit',async e=>{e.preventDefault();if(!saveEditor)return;const b=e.currentTarget.querySelector('button[type=submit]');b.disabled=true;try{const result=await saveEditor();if(result?.cancelled)return;$('editor').close();await navigate(state.page);notice('操作成功');if(result?.secret)showSecret(result.secret);}catch(e){$('editor-error').textContent=e.message;}finally{b.disabled=false;}});
(async()=>{
  const hash=new URLSearchParams(location.hash.slice(1));
  const ticket=hash.get('luci_ticket');
  if(ticket){
    history.replaceState(null,'',location.pathname+location.search);
    try{await api('/luci-login','POST',{ticket});showApp();return;}
    catch(e){showLogin();$('login-error').textContent='LuCI 会话认证失败或授权已过期，请从 LuCI 页面重新点击打开。';return;}
  }
  try{await api('/config');showApp();}
  catch(e){showLogin();if(!/401|登录|认证|未授权/.test(e.message))$('login-error').textContent=e.message;}
})();
