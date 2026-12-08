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
  keys: ['下游密钥', '管理客户端访问权限与模型白名单'],
  usage: ['用量统计', '按下游密钥查看请求及 Token 使用量'],
  logs: ['请求日志', '查询请求记录并清理历史日志'],
  settings: ['日志设置', '配置自动清理与近期日志保护策略']
};
const protocols = { chat:'OpenAI Chat', responses:'OpenAI Responses', anthropic:'Anthropic', gemini:'Gemini' };
const state = { page:'dashboard', config:null, generation:0, period:'today', from:'', to:'', logKey:'', limit:50, cursors:[''], next:'' };
const num = n => Number(n || 0).toLocaleString('zh-CN');
const tokenNum = n => {
  const value = Number(n || 0);
  if (!Number.isFinite(value)) return '0';
  const units = [[1e12,'T'],[1e9,'B'],[1e6,'M']];
  const unit = units.find(([size]) => Math.abs(value) >= size);
  return unit ? `${(value / unit[0]).toFixed(value / unit[0] >= 100 ? 0 : 1).replace(/\.0$/,'')}${unit[1]}` : num(value);
};
const path = (collection,id) => `/${collection}/${encodeURIComponent(id)}`;
async function api(endpoint, method='GET', body) {
  const options = { method, credentials:'same-origin', cache:'no-store', headers:{ Accept:'application/json' } };
  if (method !== 'GET') {
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(body ?? {});
  }
  const response = await fetch('/api/admin' + endpoint, options);
  const payload = await response.json().catch(() => ({}));
  if (!response.ok) {
    if (response.status === 401 && endpoint !== '/login') showLogin();
    throw new Error(payload.error || `请求失败 (${response.status})`);
  }
  return payload;
}
function showLogin() {
  state.generation++;
  state.config = null;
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
  navigate(state.page);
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
  headers.forEach(h => hr.append(el('th',h)));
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
  if (!confirm(`确定删除或停用「${label}」？`)) return;
  await api(path(collection,id),'DELETE'); await navigate(state.page); notice('操作成功');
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
  const selectAll = button('全选',() => {
    const available = entries.filter(entry=>!entry.configured);
    const checked = available.some(entry=>!entry.checkbox.checked);
    available.forEach(entry=>{entry.checkbox.checked = checked;});
    updateControls();
  });
  const retryScan = button('重新扫描',scan);
  const importButton = button('导入所选',importModels,'primary');
  const controls = actions(retryScan,selectAll,importButton);
  dialog.replaceChildren(header,status,search,results,controls);
  let entries = [];
  let importing = false;
  const active = () => dialog.open && header.isConnected;
  dialog.oncancel = event => { if (importing) event.preventDefault(); };
  dialog.showModal();
  return scan();

  function setStatus(text,error=false) {
    status.textContent = text;
    status.className = error ? 'error' : 'muted';
  }
  function updateControls() {
    const available = entries.filter(entry=>!entry.configured);
    const selected = available.filter(entry=>entry.checkbox.checked);
    close.disabled = importing;
    selectAll.hidden = importButton.hidden = available.length === 0;
    selectAll.disabled = importing;
    selectAll.textContent = available.length && selected.length === available.length ? '取消全选' : '全选';
    importButton.disabled = importing || selected.length === 0;
    importButton.textContent = importing ? '正在导入…' : `导入所选（${selected.length}）`;
    entries.forEach(entry=>{entry.checkbox.disabled = entry.alias.disabled = importing || entry.configured;});
  }
  async function scan() {
    retryScan.hidden = true;
    updateControls();
    setStatus('正在扫描上游模型…');
    try {
      const result = await api(endpoint+'/scan');
      if (!active()) return;
      entries = (result.models || []).map(model=>{
        const checkbox = el('input');
        checkbox.type = 'checkbox';
        checkbox.setAttribute('aria-label',`选择 ${model.id}`);
        checkbox.addEventListener('change',updateControls);
        const alias = el('input');
        alias.value = model.id.replace(/[^a-zA-Z0-9_.:-]+/g,'-').slice(0,128);
        alias.maxLength = 128;
        alias.setAttribute('aria-label',`${model.id} 的公开模型 ID`);
        const outcome = el('span','—');
        return { model,checkbox,alias,outcome,configured:false };
      });
      if (entries.length === 0) {
        setStatus('上游未返回可发现的模型。');
        retryScan.hidden = false;
        return;
      }
      renderEntries();
      setStatus(`发现 ${entries.length} 个模型。勾选需要导入的模型，并确认公开模型 ID。`);
      updateControls();
    } catch (error) {
      if (!active()) return;
      setStatus(`扫描失败：${error.message}`,true);
      retryScan.hidden = false;
    }
  }
  async function importModels() {
    const selected = entries.filter(entry=>entry.checkbox.checked && !entry.configured);
    if (!active() || importing || !selected.length) return;
    const models = selected.map(({model,alias})=>({upstream_model:model.id,id:alias.value.trim()}));
    const invalidIndex = models.findIndex(model=>!/^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$/.test(model.id));
    if (invalidIndex !== -1) {
      setStatus('公开模型 ID 须以字母或数字开头，最多 128 个字符，可使用字母、数字、下划线、点、冒号和连字符。',true);
      selected[invalidIndex].alias.focus();
      return;
    }
    importing = true;
    updateControls();
    setStatus(`正在导入 ${models.length} 个模型…`);
    try {
      const {inserted,skipped} = await api(endpoint+'/import','POST',{models});
      if (!active()) return;
      const summary = `已导入 ${inserted} 个模型，跳过 ${skipped} 个。`;
      if (!skipped) {
        selected.forEach(entry=>markConfigured(entry,'已导入'));
        setStatus(summary);
        return;
      }
      try {
        const config = await api('/config');
        if (!active()) return;
        const configured = config.models || [];
        const upstreamID = id => channel.protocol === 'gemini' ? id.replace(/^models\//,'') : id;
        const routes = new Map(configured.filter(model=>model.channel_id === channel.id).map(model=>[upstreamID(model.upstream_model),model.id]));
        const publicIDs = new Set(configured.map(model=>model.id));
        selected.forEach((entry,index)=>{
          const {upstream_model,id} = models[index];
          const existingID = routes.get(upstreamID(upstream_model));
          if (existingID) markConfigured(entry,`已配置：${existingID}`);
          else {
            entry.outcome.textContent = publicIDs.has(id) ? '公开模型 ID 已占用，可修改后重试' : '未找到导入后的路由';
            entry.outcome.className = 'error';
          }
        });
        setStatus(summary,selected.some(entry=>!entry.configured));
      } catch (error) {
        if (active()) setStatus(`${summary}无法核对模型路由：${error.message}`,true);
      }
    } catch (error) {
      if (active()) setStatus(`导入请求失败：${error.message}`,true);
    } finally {
      importing = false;
      if (active()) updateControls();
    }
  }
  function renderEntries() {
    const query = search.value.trim().toLocaleLowerCase();
    const visible = entries.filter(({model}) => `${model.id} ${model.name || ''}`.toLocaleLowerCase().includes(query));
    results.replaceChildren(visible.length ? table(['选择','上游模型 ID','名称','公开模型 ID','导入结果'],visible.map(({model,checkbox,alias,outcome})=>[checkbox,model.id,model.name || '—',alias,outcome])) : el('p','没有匹配的模型。','empty'));
  }
  function markConfigured(entry,text) {
    entry.configured = true;
    entry.checkbox.checked = false;
    entry.outcome.textContent = text;
    entry.outcome.className = '';
  }
}
function routeEditor(row) {
  const r = row || {};
  editor(row ? '编辑模型路由' : '新增模型路由',[
    field('id','公开模型 ID',r.id,{required:true,readOnly:!!row}),
    field('channel_id','上游渠道',r.channel_id,{options:[['','请选择'],...state.config.channels.map(c=>[c.id,c.name || c.id])],required:true}),
    field('upstream_model','上游模型',r.upstream_model,{required:true}),
    field('capabilities','能力列表',(r.capabilities || []).join('\n'),{textarea:true,help:'每行一个能力，可留空'}),
    field('enabled','启用',r.enabled ?? true,{type:'checkbox'})
  ],async () => api(path('models',value('id').trim()),'PUT',{channel_id:value('channel_id'),upstream_model:value('upstream_model'),capabilities:listValue('capabilities'),enabled:value('enabled')}));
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
  const models = new Map(state.config.models.map(m=>[m.id,m]));
  (r.models || []).forEach(id=>{if(!models.has(id))models.set(id,{id,channel_id:''});});
  const channelName = id => state.config.channels.find(channel=>channel.id===id)?.name || id || '未知渠道';
  models.forEach((model,id) => {
    const label = el('label',null,'model-choice');
    const check = el('input'); check.type = 'checkbox'; check.name = 'allowed-model'; check.value = id; check.checked = (r.models || []).includes(id);
    const info = el('span',null,'model-choice-info');
    info.append(el('strong',id),el('small',`上游渠道：${channelName(model.channel_id)}`));
    label.append(check,info); choices.append(label);
  });
  choices.append(el('small','请勾选此密钥可以访问的模型；模型白名单为空时不会开放任何模型。'));
  editor(row ? '编辑下游密钥' : '新增下游密钥',[
    field('name','名称',r.name,{required:true}),
    field('expires_at','到期时间',localDateTime(r.expires_at),{type:'datetime-local',help:'按浏览器本地时间设置，留空表示长期有效。'}),
    field('token_limit','累计 Token 上限',r.token_limit || '',{type:'number',min:0,help:'留空或填 0 表示不限。按上游返回的用量记账。'}),
    choices,field('enabled','启用',r.enabled ?? true,{type:'checkbox'})
  ],async () => {
    const models = Array.from($('editor-fields').querySelectorAll('input[name="allowed-model"]:checked'),c=>c.value);
    const expires = value('expires_at');
    const limit = Number(value('token_limit') || 0);
    if (!Number.isSafeInteger(limit) || limit < 0) throw new Error('累计 Token 上限须为非负整数。');
    const result = await api(row ? path('keys',r.id) : '/keys',row ? 'PUT' : 'POST',{
      name:value('name'),models,enabled:value('enabled'),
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
function listPage(page) {
  const c = state.config;
  if (page === 'channels') {
    const box = panel('渠道列表',button('新增渠道',()=>channelEditor(),'primary'));
    box.append(table(['ID','名称','协议','上游地址','密钥','操作'],c.channels.map(r=>[r.id,r.name,protocols[r.protocol] || r.protocol,r.base_url,r.api_key_set ? '已设置' : '未设置',actions(button('发现模型',()=>discoverModels(r)),button('编辑',()=>channelEditor(r)),button('删除',()=>remove('channels',r.id,r.name),'danger'))]))); return box;
  }
  if (page === 'routes') {
    const box = panel('模型列表',button('新增模型',()=>routeEditor(),'primary'));
    box.append(table(['公开模型','上游渠道','上游模型','能力','状态','操作'],c.models.map(r=>[r.id,c.channels.find(x=>x.id===r.channel_id)?.name || r.channel_id,r.upstream_model,(r.capabilities || []).join(', '),enabled(r.enabled),actions(button('编辑',()=>routeEditor(r)),button('删除',()=>remove('models',r.id,r.id),'danger'))]))); return box;
  }
  const box = panel('密钥列表',button('新增密钥',()=>keyEditor(),'primary'));
  box.append(table(['ID','名称','模型白名单','到期时间','累计 Token 上限','状态','操作'],c.keys.map(r=>[r.id,r.name,(r.models || []).join(', ') || '—',r.expires_at ? new Date(r.expires_at).toLocaleString('zh-CN') : '不限',r.token_limit ? tokenNum(r.token_limit) : '不限',r.expires_at && Date.parse(r.expires_at)<=Date.now() && r.enabled ? el('span','已到期','pill') : enabled(r.enabled),actions(button('编辑',()=>keyEditor(r)),button('轮换',async()=>{if (!confirm('确定轮换密钥？原密钥将失效。')) return; const result=await api(path('keys',r.id)+'/rotate','POST'); await navigate('keys'); if(result.key) showSecret(result.key);}),button('停用',()=>remove('keys',r.id,r.name),'danger'))]))); return box;
}
function metric(label,value,formatter=num) { const card=el('div',null,'metric'); card.append(el('span',label,'muted'),el('strong',formatter(value))); return card; }
function usageTable(rows) { return table(['密钥名称','密钥 ID','请求','输入 Token','输出 Token','合计 Token','用量未知请求'],rows.map(r=>[r.key_name,r.key_id,num(r.requests),tokenNum(r.input_tokens),tokenNum(r.output_tokens),tokenNum(r.total_tokens),num(r.unknown_requests)])); }
function usageCards(rows) { const cards=el('div',null,'cards'); [['请求数','requests',num],['输入 Token','input_tokens',tokenNum],['输出 Token','output_tokens',tokenNum],['合计 Token','total_tokens',tokenNum],['未知用量请求','unknown_requests',num]].forEach(([label,key,formatter])=>cards.append(metric(label,rows.reduce((sum,r)=>sum+Number(r[key] || 0),0),formatter))); return cards; }
async function dashboard() {
  const rows=(await api('/usage?period=today')).rows || [];
  const cards=el('div',null,'cards'); const c=state.config;
  cards.append(metric('上游渠道',c.channels.length),metric('模型路由',c.models.length),metric('已启用密钥',c.keys.filter(k=>k.enabled).length));
  const box=panel('今日密钥用量'); box.append(usageTable(rows));
  const wrap=el('div'); wrap.append(cards,usageCards(rows),box); return wrap;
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
  const wrap=el('div'); wrap.append(box,usageCards(rows)); const details=panel('按密钥统计'); details.append(el('p',`${result.from || ''} — ${result.to || ''}`,'muted'),usageTable(rows)); wrap.append(details); return wrap;
}
async function logsPage() {
  const box=panel('日志列表'); const filters=el('div',null,'filters');
  const key=select([['','全部密钥'],...state.config.keys.map(k=>[k.id,k.name || k.id])],state.logKey); key.setAttribute('aria-label','密钥筛选');
  const size=select([['20','20 条/页'],['50','50 条/页'],['100','100 条/页']],String(state.limit)); size.setAttribute('aria-label','每页条数');
  filters.append(key,size,button('筛选',()=>{state.logKey=key.value;state.limit=Number(size.value);state.cursors=[''];return navigate('logs');},'primary'),button('清理日志',clearLogs,'danger')); box.append(filters);
  const query=new URLSearchParams({limit:state.limit}); if(state.logKey)query.set('key_id',state.logKey); if(state.cursors.at(-1))query.set('before',state.cursors.at(-1));
  const result=await api('/logs?'+query); state.next=result.next_before || '';
  box.append(el('p',`日志存储：${num(result.bytes)} 字节`,'muted'));
  box.append(table(['时间','IP','密钥','模型','协议','状态','输入 Token','输出 Token','合计 Token','耗时(ms)'],(result.rows || []).map(r=>[r.time,r.ip,r.key_name || r.key_id,r.model,protocols[r.protocol] || r.protocol,r.status,r.usage_known?tokenNum(r.input_tokens):'未知',r.usage_known?tokenNum(r.output_tokens):'未知',r.usage_known?tokenNum(r.total_tokens):'未知',num(r.duration_ms)])));
  const pagination=el('div',null,'pagination');
  const prev=button('上一页',()=>{state.cursors.pop();return navigate('logs');}); prev.disabled=state.cursors.length<=1;
  const next=button('下一页',()=>{state.cursors.push(state.next);return navigate('logs');}); next.disabled=!state.next;
  pagination.append(prev,el('span',`第 ${state.cursors.length} 页`),next); box.append(pagination); return box;
}
function clearLogs(){
  editor('清理日志',[field('before','清理此时间之前的记录（可选）','',{type:'datetime-local',help:'留空将请求清理全部日志，近期保护策略仍由服务端执行。'})],async()=>{
    const before=value('before'); if(!confirm('确定清理日志？此操作不可撤销。')) throw new Error('已取消清理');
    const query=before ? '?'+new URLSearchParams({before:new Date(before).toISOString()}) : '';
    await api('/logs'+query,'DELETE'); state.cursors=[''];
  });
}
function settingsPage(){
  const box=panel('自动清理'); const f=el('form'); const r=state.config.retention || {};
  f.append(field('max_age_days','最长保留天数',r.max_age_days,{type:'number',min:0,required:true}),field('max_bytes','最大存储字节数',r.max_bytes,{type:'number',min:0,required:true}),field('protect_minutes','近期保护分钟数',r.protect_minutes,{type:'number',min:0,required:true}));
  const submit=el('button','保存设置','primary'); submit.type='submit'; f.append(submit);
  f.addEventListener('submit',async e=>{e.preventDefault(); submit.disabled=true; try{const payload=Object.fromEntries(['max_age_days','max_bytes','protect_minutes'].map(k=>[k,Number(f.elements.namedItem(k).value)])); await api('/retention','PUT',payload);await navigate('settings');notice('设置已保存');} catch(e){notice(e.message,true);} finally{submit.disabled=false;}}); box.append(f); return box;
}
async function navigate(page){
  state.page=page; const generation=++state.generation; notice();
  $('page-title').textContent=pages[page][0]; $('page-subtitle').textContent=pages[page][1];
  $('nav').querySelectorAll('button').forEach(b=>{b.classList.toggle('active',b.dataset.page===page);});
  $('content').replaceChildren(el('p','加载中…','muted'));
  try {
    const config=await api('/config'); if(generation!==state.generation)return;
    state.config={...config,channels:config.channels || [],models:config.models || [],keys:config.keys || []};
    const node=await (page==='dashboard'?dashboard():page==='usage'?usagePage():page==='logs'?logsPage():page==='settings'?settingsPage():listPage(page));
    if(generation===state.generation)$('content').replaceChildren(node);
  } catch(e){if(generation===state.generation){$('content').replaceChildren();notice(e.message,true);}}
}
$('login-form').addEventListener('submit',async e=>{e.preventDefault();const b=e.currentTarget.querySelector('button');b.disabled=true;$('login-error').textContent='';try{await api('/login','POST',{password:$('password').value});showApp();}catch(e){$('login-error').textContent=e.message;}finally{b.disabled=false;}});
$('logout').addEventListener('click',async()=>{try{await api('/logout','POST');showLogin();}catch(e){notice(e.message,true);}});
$('nav').addEventListener('click',e=>{const b=e.target.closest('button[data-page]');if(b)navigate(b.dataset.page);});
$('refresh').addEventListener('click',()=>navigate(state.page));
$('close-editor').addEventListener('click',()=>$('editor').close()); $('cancel-editor').addEventListener('click',()=>$('editor').close());
$('editor').addEventListener('close',()=>{$('editor-fields').replaceChildren();$('editor-form').querySelector('button[type=submit]').hidden=false;saveEditor=null;});
$('editor-form').addEventListener('submit',async e=>{e.preventDefault();if(!saveEditor)return;const b=e.currentTarget.querySelector('button[type=submit]');b.disabled=true;try{const result=await saveEditor();$('editor').close();await navigate(state.page);notice('操作成功');if(result?.secret)showSecret(result.secret);}catch(e){$('editor-error').textContent=e.message;}finally{b.disabled=false;}});
api('/config').then(showApp).catch(e=>{showLogin(); if(!/401|登录|认证|未授权/.test(e.message)) $('login-error').textContent=e.message;});
