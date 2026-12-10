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
  reasoning: ['思考等级映射', '按来源协议配置跨协议思考等级转换'],
  keys: ['下游密钥', '管理客户端访问权限与模型白名单'],
  usage: ['用量统计', '按下游密钥和模型查看请求、Token 和缓存用量'],
  logs: ['请求日志', '查询请求记录'],
  settings: ['设置', '管理日志保留和数据清理']
};
const protocols = { chat:'OpenAI Chat', responses:'OpenAI Responses', anthropic:'Anthropic', gemini:'Gemini' };
const state = { page:sessionStorage.getItem('admin-page') || 'dashboard', config:null, generation:0, period:'today', from:'', to:'',
  logKey:'', logModel:'', logChannel:'', logModels:[], logChannels:[], limit:50, cursors:[''],
  routes:{ query:'', page:1, size:20 }, reasoning:{ source:'', drafts:new Map(), pending:null },
  expandedUsage:{ key:new Set(), model:new Set() } };
if (!Object.hasOwn(pages,state.page)) state.page='dashboard';
const refreshPages = new Set(['dashboard','usage','logs']);
let autoRefreshBusy = false;
let autoRefreshTimer = null;
let navigating = false;

function canAutoRefresh() {
  return !$('app').hidden && !document.hidden && !$('editor').open && !$('discovery').open &&
    !bubbleVisible() && !document.activeElement?.matches('input,select,textarea,.token-number,.usage-expand');
}
const num = n => Number(n || 0).toLocaleString('zh-CN');
const { token:tokenNum, integer:tokenInteger, grouped:groupedInteger, percent:cachePercent, totals:usageTotals,
  parseJSON:parseTokenResponse, usageTable, logFilters, logPage, hideBubble, bubbleVisible } = window.UsageDisplay;
const path = (collection,id) => `/${collection}/${encodeURIComponent(id)}`;
const defaultPublicModelID = (channelID,upstreamModelID) => `${channelID}-${upstreamModelID}`.replace(/[^a-zA-Z0-9_.:-]+/g,'-').slice(0,128);
async function api(endpoint, method='GET', body) {
  const options = { method, credentials:'same-origin', cache:'no-store', headers:{ Accept:'application/json' } };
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
  state.config = null;
  state.routes = { query:'', page:1, size:20 };
  state.reasoning = { source:'', drafts:new Map(), pending:null };
  Object.assign(state,{logKey:'', logModel:'', logChannel:'', logModels:[], logChannels:[], cursors:['']});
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
    if (navigating || autoRefreshBusy || !refreshPages.has(state.page) || !canAutoRefresh()) return;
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
function editor(title, fields, save) {
  $('editor-title').textContent = title;
  $('editor-fields').replaceChildren(...fields);
  $('editor-error').textContent = '';
  saveEditor = save;
  $('editor').showModal();
}
function value(name) { const input = $('editor-form').elements.namedItem(name); return input.type === 'checkbox' ? input.checked : input.value; }
function listValue(name) { return [...new Set(value(name).split(/[\n,，]/).map(v => v.trim()).filter(Boolean))]; }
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
    field('upstream_model','上游模型',r.upstream_model,{required:true}),
    field('capabilities','能力列表',(r.capabilities || []).join('\n'),{textarea:true,help:'每行一个能力，可留空'}),
    field('enabled','启用',r.enabled ?? true,{type:'checkbox'})
  ],async () => api(path('models',value('id').trim()),'PUT',{channel_id:value('channel_id'),upstream_model:value('upstream_model'),capabilities:listValue('capabilities'),enabled:value('enabled')}));
  if (!row) {
    const id = $('editor-form').elements.namedItem('id');
    const channel = $('editor-form').elements.namedItem('channel_id');
    const upstream = $('editor-form').elements.namedItem('upstream_model');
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
}
function localDateTime(dateString) {
  if (!dateString) return '';
  const date = new Date(dateString);
  if (Number.isNaN(date.getTime())) return '';
  const pad = value => String(value).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth()+1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}
function keyEditor(row) {
  const r = row || {};
  const choices = el('div',null,'field');
  choices.append(el('label','允许访问的模型'));
  const search = el('input'); search.type = 'search'; search.placeholder = '搜索公开模型、上游渠道或上游模型…'; search.setAttribute('aria-label','搜索允许访问的模型');
  const clearModels = button('清空模型授权',()=>{
    allModels.checked = false;
    modelChoices.forEach(({check})=>{check.checked = false;});
    syncAllModels();
  });
  const modelFilters = el('div',null,'filters');
  modelFilters.append(search,clearModels);
  choices.append(modelFilters);
  const allModelsWrap = el('label',null,'model-choice');
  const allModels = el('input'); allModels.type = 'checkbox'; allModels.name = 'all-models'; allModels.checked = Boolean(r.all_models);
  allModelsWrap.append(allModels,el('span','允许访问所有模型'));
  choices.append(allModelsWrap);
  const modelChoices = [];
  const models = new Map(state.config.models.map(m=>[m.id,m]));
  (r.models || []).forEach(id=>{if(!models.has(id))models.set(id,{id,channel_id:''});});
  const channelName = id => state.config.channels.find(channel=>channel.id===id)?.name || id || '未知渠道';
  models.forEach((model,id) => {
    const label = el('label',null,'model-choice');
    const check = el('input'); check.type = 'checkbox'; check.name = 'allowed-model'; check.value = id; check.checked = (r.models || []).includes(id);
    const info = el('span',null,'model-choice-info');
    info.append(el('strong',id),el('small',`上游渠道：${channelName(model.channel_id)}`));
    label.append(check,info); choices.append(label);
    modelChoices.push({label,check,haystack:`${id} ${model.upstream_model || ''} ${channelName(model.channel_id)}`.toLocaleLowerCase()});
  });
  const filterModels = () => modelChoices.forEach(item=>{ item.label.hidden = !item.haystack.includes(search.value.trim().toLocaleLowerCase()); });
  const syncAllModels = () => modelChoices.forEach(item=>{ item.check.disabled = allModels.checked; });
  search.addEventListener('input',filterModels);
  allModels.addEventListener('change',syncAllModels);
  syncAllModels();
  choices.append(el('small','勾选“允许访问所有模型”后，此密钥可访问当前及之后添加的所有模型；未勾选时仅允许所选模型，空白列表不开放模型。'));
  const tokenLimit = field('token_limit','累计 Token 上限',r.token_limit || '',{help:'留空或填 0 表示不限。按上游返回的用量记账。'});
  tokenLimit.querySelector('input').inputMode = 'numeric';
  editor(row ? '编辑下游密钥' : '新增下游密钥',[
    field('name','名称',r.name,{required:true}),
    field('expires_at','到期时间',localDateTime(r.expires_at),{type:'datetime-local',help:'按浏览器本地时间设置，留空表示长期有效。'}),
    tokenLimit,
    choices,field('enabled','启用',r.enabled ?? true,{type:'checkbox'})
  ],async () => {
    const models = Array.from($('editor-fields').querySelectorAll('input[name="allowed-model"]:checked'),c=>c.value);
    const expires = value('expires_at');
    const limitInput = value('token_limit').trim() || '0';
    if (!/^\d+$/.test(limitInput)) throw new Error('累计 Token 上限须为非负整数。');
    const limit = BigInt(limitInput);
    if (limit > 9_223_372_036_854_775_807n) throw new Error('累计 Token 上限不能超过 9223372036854775807。');
    const result = await api(row ? path('keys',r.id) : '/keys',row ? 'PUT' : 'POST',{
      name:value('name'),models,all_models:$('editor-form').elements.namedItem('all-models').checked,enabled:value('enabled'),
      expires_at:expires ? new Date(expires).toISOString() : null,
      token_limit:limit
    });
    return result.key ? {secret:result.key} : result;
  });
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
    box.append(table(['ID','名称','协议','上游地址','密钥','操作'],c.channels.map(r=>[r.id,r.name,protocols[r.protocol] || r.protocol,r.base_url,r.api_key_set ? '已设置' : '未设置',actions(button('发现模型',()=>discoverModels(r)),button('编辑',()=>channelEditor(r)),button('删除',()=>remove('channels',r.id,r.name),'danger'))]))); return box;
  }
  if (page === 'routes') return routesPage(c);
  const box = panel('密钥列表',button('新增密钥',()=>keyEditor(),'primary'));
  box.append(table(['ID','名称','模型白名单','到期时间','累计 Token 上限','状态','操作'],c.keys.map(r=>[r.id,r.name,modelWhitelistSummary(r),r.expires_at ? new Date(r.expires_at).toLocaleString('zh-CN') : '不限',r.token_limit ? tokenNum(r.token_limit) : '不限',r.expires_at && Date.parse(r.expires_at)<=Date.now() && r.enabled ? el('span','已到期','pill') : enabled(r.enabled),actions(button('编辑',()=>keyEditor(r)),button('轮换',async()=>{if (!confirm('确定轮换密钥？原密钥将失效。')) return; const result=await api(path('keys',r.id)+'/rotate','POST'); await navigate('keys'); if(result.key) showSecret(result.key);}),button('停用',()=>remove('keys',r.id,r.name),'danger'))]))); return box;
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
    const rows=(source.source_levels||[]).map(level=>[effortLabel(level,source.id),...targets.map(target=>{
      const supported=target.target_levels||[]; const value=currentValue(source.id,target.id,level);
      const sel=el('select'); sel.setAttribute('aria-label',`${reasoningProtocols[source.id]||source.id} ${effortLabel(level,source.id)} → ${reasoningProtocols[target.id]||target.id}`);
      const def=data.defaults?.[source.id]?.[target.id]?.[level];
      const fallback=def == null ? '不支持' : effortLabel(def,target.id);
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
    const generation=state.generation, root=$('content'); setBusy(true);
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
        $('content').replaceChildren(reasoningPage(result));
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
  const keyName = row => currentNames.get(row.key_id) || row.key_name || '已删除密钥';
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
async function dashboard() {
  const rows=(await api('/usage?period=today')).rows || [];
  const cards=el('div',null,'cards'); const c=state.config;
  cards.append(metric('上游渠道',c.channels.length),metric('模型路由',c.models.length),metric('已启用密钥',c.keys.filter(k=>k.enabled).length));
  const wrap = el('div');
  wrap.dataset.refreshData = '';
  wrap.append(cards,usageCards(rows),...usagePanels(rows));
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
  const query=new URLSearchParams({period:state.period}); if(state.period==='custom'){query.set('from',state.from);query.set('to',state.to);}
  const result=await api('/usage?'+query); const rows=result.rows || [];
  const wrap = el('div');
  const data = el('div');
  data.dataset.refreshData = '';
  const periodLabel = `${result.from || ''} — ${result.to || ''}`;
  data.append(usageCards(rows),...usagePanels(rows,periodLabel));
  wrap.append(box,data);
  return wrap;
}
function usagePanels(rows,periodLabel='') {
  return [['key','按密钥统计'],['model','按模型统计']].map(([mode,title]) => {
    const details = panel(title);
    if (periodLabel) details.append(el('p',periodLabel,'muted'));
    const groups = usageGroups(rows,mode).sort((a,b) => a.name.localeCompare(b.name,'zh-CN') || a.id.localeCompare(b.id,'zh-CN'));
    details.append(usageTable(groups,mode,{expanded:state.expandedUsage[mode]}));
    return details;
  });
}
async function logsPage(includeFilters=false) {
  const generation = state.generation;
  const query = new URLSearchParams({limit:state.limit});
  const params = { key_id:state.logKey, model:state.logModel, channel:state.logChannel, before:state.cursors.at(-1) };
  for (const [key,value] of Object.entries(params)) if (value) query.set(key,value);
  if (includeFilters) query.set('include_filters','1');
  const result = await api('/logs?'+query);
  if (includeFilters && generation === state.generation) {
    state.logModels = result.models || [];
    state.logChannels = result.channels || [];
  }

  const box = panel('请求日志');
  box.append(logFilters({
    keys:(state.config?.keys || []).map(k => [k.id,k.name || k.id]),
    models:state.logModels.map(name => [name,name]),
    channels:state.logChannels.map(name => [name,name]),
    key:state.logKey,
    model:state.logModel,
    channel:state.logChannel,
    limit:state.limit,
    onApply({key,model,channel,limit}) {
      Object.assign(state,{logKey:key, logModel:model, logChannel:channel, limit:Number(limit), cursors:['']});
      return navigate('logs');
    }
  }));

  const data = el('div');
  data.dataset.refreshData = '';
  const nextCursor = result.next_before || '';
  data.append(el('p',`日志存储：${num(result.bytes)} 字节`,'muted'),logPage({
    rows:result.rows || [],
    page:state.cursors.length,
    hasPrevious:state.cursors.length > 1,
    hasNext:Boolean(nextCursor),
    onPrevious() {
      state.cursors.pop();
      return navigate('logs');
    },
    onNext() {
      state.cursors.push(nextCursor);
      return navigate('logs');
    }
  }));
  box.append(data);
  return box;
}
function clearLogs(){
  editor('清理日志',[field('before','清理此时间之前的记录（可选）','',{type:'datetime-local',help:'留空将清理全部请求日志。'})],async()=>{
    const before=value('before'); if(!confirm('确定清理日志？此操作不可撤销。')) throw new Error('已取消清理');
    const query=before ? '?'+new URLSearchParams({before:new Date(before).toISOString()}) : '';
    await api('/logs'+query,'DELETE'); state.cursors=[''];
  });
}
function settingsPage(){
  const box=panel('自动清理'); const f=el('form'); const r=state.config.retention || {};
  const managedHint = '此项由 LuCI 或服务启动参数管理。';
  f.append(
    field('max_age_days', '日志明细保留天数', r.max_age_days || '', {
      type: 'number', min: 0, readOnly: r.age_managed,
      placeholder: r.age_managed ? '' : '填写 1 到 365，留空或填 0 关闭按天数清理。',
      help: r.age_managed ? `${r.max_age_days ? '' : '已关闭按天数清理。'}${managedHint}` : ''
    }),
    field('max_bytes', '日志明细存储上限', r.max_bytes, {
      required: true, readOnly: r.size_managed,
      placeholder: r.size_managed ? '' : '可加 1024 进制的 K、M、G 后缀，例如 1M',
      help: r.size_managed ? managedHint : ''
    })
  );
  if (!r.age_managed && f.elements.namedItem('max_age_days')) f.elements.namedItem('max_age_days').max = 365;
  const submit = el('button', '保存设置', 'primary');
  submit.type = 'submit';
  if (!r.age_managed || !r.size_managed) f.append(submit);
  f.addEventListener('submit', async e => {
    e.preventDefault();
    submit.disabled = true;
    try {
      const payload = {};
      if (!r.age_managed) payload.max_age_days = f.elements.namedItem('max_age_days').value || null;
      if (!r.size_managed) payload.max_bytes = f.elements.namedItem('max_bytes').value.trim();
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
  const download = button('下载当前保留日志', () => {
    const link = el('a');
    link.href = '/api/admin/logs/export';
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.click();
  }, 'primary');
  const analysis = el('a', '打开离线日志分析');
  analysis.href = '/analysis.html';
  analysis.target = '_blank';
  analysis.rel = 'noopener noreferrer';
  const links = el('div', null, 'actions');
  links.append(download, analysis);
  tools.append(links);
  const wrap = el('div');
  wrap.append(box, usage, logs, tools);
  return wrap;
}
async function refreshData() {
  const page = state.page;
  const generation = state.generation;
  const content = $('content');
  try {
    const view = await (page === 'dashboard' ? dashboard() : page === 'usage' ? usagePage() : logsPage());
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

async function navigate(page,{refreshLogFilters=false}={}){
  navigating = true;
  if (!Object.hasOwn(pages,page)) page='dashboard';
  const includeLogFilters = page === 'logs' && (refreshLogFilters || state.page !== 'logs');
  state.page=page; sessionStorage.setItem('admin-page',page);
  const generation=++state.generation; notice();
  hideBubble();
  $('page-title').textContent=pages[page][0]; $('page-subtitle').textContent=pages[page][1];
  $('nav').querySelectorAll('button').forEach(b=>{b.classList.toggle('active',b.dataset.page===page);});
  $('content').replaceChildren(el('p','加载中…','muted'));
  try {
    const config=await api('/config'); if(generation!==state.generation)return;
    state.config={...config,channels:config.channels || [],models:config.models || [],keys:config.keys || []};
    if (page === 'reasoning') {
      await state.reasoning.pending;
      if (generation !== state.generation) return;
      const data = await api('/reasoning-mappings');
      if (generation === state.generation) $('content').replaceChildren(reasoningPage(data));
      return;
    }
    const node=await (page==='dashboard'?dashboard():page==='usage'?usagePage():page==='logs'?logsPage(includeLogFilters):page==='settings'?settingsPage():listPage(page));
    if(generation===state.generation)$('content').replaceChildren(node);
  } catch(e){if(generation===state.generation){$('content').replaceChildren();notice(e.message,true);}}
  finally { if (generation === state.generation) navigating = false; }
}
$('login-form').addEventListener('submit',async e=>{e.preventDefault();const b=e.currentTarget.querySelector('button');b.disabled=true;$('login-error').textContent='';try{await api('/login','POST',{password:$('password').value});showApp();}catch(e){$('login-error').textContent=e.message;}finally{b.disabled=false;}});
$('logout').addEventListener('click',async()=>{try{await api('/logout','POST');showLogin();}catch(e){notice(e.message,true);}});
const mobileNav = window.matchMedia('(max-width:760px)');
const navToggle = $('nav-toggle');
const sidebarMenu = $('sidebar-menu');
const navBackdrop = $('nav-backdrop');
const isMenuOpen = () => navToggle.getAttribute('aria-expanded') === 'true';
function setMenuOpen(open, restoreFocus=false) {
  const expanded = open && mobileNav.matches;
  navToggle.setAttribute('aria-expanded', String(expanded));
  navBackdrop.hidden = !expanded;
  if (restoreFocus && mobileNav.matches) navToggle.focus();
}
navToggle.addEventListener('click', () => setMenuOpen(!isMenuOpen()));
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
  if (isMenuOpen()) setMenuOpen(false, true);
  navigate(b.dataset.page);
});
$('refresh').addEventListener('click',() => navigate(state.page,{refreshLogFilters:true}));
$('close-editor').addEventListener('click',()=>$('editor').close()); $('cancel-editor').addEventListener('click',()=>$('editor').close());
$('editor').addEventListener('close',()=>{$('editor-fields').replaceChildren();$('editor-form').querySelector('button[type=submit]').hidden=false;saveEditor=null;});
$('editor-form').addEventListener('submit',async e=>{e.preventDefault();if(!saveEditor)return;const b=e.currentTarget.querySelector('button[type=submit]');b.disabled=true;try{const result=await saveEditor();$('editor').close();await navigate(state.page);notice('操作成功');if(result?.secret)showSecret(result.secret);}catch(e){$('editor-error').textContent=e.message;}finally{b.disabled=false;}});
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
