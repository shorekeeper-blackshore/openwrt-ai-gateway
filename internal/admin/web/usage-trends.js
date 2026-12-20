'use strict';

function trendLine(points) {
  let path = `M${points[0].join(' ')}`;
  for (let i = 1; i < points.length; i++) {
    const [x0,y0] = points[i-1], [x1,y1] = points[i];
    const mid = (x0 + x1) / 2;
    // Horizontal tangents prevent overshooting adjacent measurements.
    path += ` C${mid} ${y0} ${mid} ${y1} ${x1} ${y1}`;
  }
  return path;
}

function trendHitSeries(lines, x, y, width, height, radius) {
  const last = lines[0].length - 1;
  const dx = last ? width / last : 0;
  const first = last ? Math.max(0,Math.floor((x - radius) / dx)) : 0;
  const end = last ? Math.min(last,Math.ceil((x + radius) / dx)) : 0;
  const limit = radius ** 2;
  function segmentDistance(ax,ay,bx,by) {
    const vx = bx-ax, vy = by-ay;
    const t = Math.max(0,Math.min(1,((x-ax)*vx+(y-ay)*vy)/(vx*vx+vy*vy)));
    return (x-ax-t*vx)**2 + (y-ay-t*vy)**2;
  }
  return lines.flatMap((line,j) => {
    for (let i = first; i <= end; i++) {
      if (line[i] === null) continue;
      const px = last ? i * dx : width / 2, py = line[i] * height;
      if ((px-x)**2 + (py-y)**2 <= limit) return [j];
      if (i === end || line[i+1] === null) continue;
      const qy = line[i+1] * height;
      let ax = px, ay = py;
      // Sample the same cubic used by trendLine in screen pixels, including steep lines.
      for (let k = 1; k <= 16; k++) {
        const t = k/16, eased = t*t*(3-2*t);
        const bx = px + dx*(1.5*t - 1.5*t*t + t*t*t), by = py+(qy-py)*eased;
        if (segmentDistance(ax,ay,bx,by) <= limit) return [j];
        ax = bx; ay = by;
      }
    }
    return [];
  });
}

const trendTick = new Intl.NumberFormat('en',{notation:'compact',maximumFractionDigits:2});

function trendStep(peak) {
  if (peak <= 4) return 1;
  const step = peak / 4;
  const base = 10 ** Math.floor(Math.log10(step));
  return ([1,2,2.5,5,10].find(n => n * base >= step) || 10) * base;
}

function trendColor(index) {
  const colors = ['#5377cf','#8a5bc2','#008677','#bd506f','#ad651e','#2380ac','#638422','#9c5b84'];
  return colors[index] || `hsl(${(index * 137.508) % 360} 58% ${index % 2 ? 45 : 54}%)`;
}

function usageTrendIndex(timeline, usageRows, config) {
  const names = new Map((config.keys || []).map(key => [key.id,key.name]));
  const keys = new Map(), models = new Map();
  const rows = timeline?.rows || [], buckets = timeline?.buckets || [];
  const add = row => {
    const historicalName = row.key_name !== row.key_id ? row.key_name : '';
    keys.set(row.key_id,names.get(row.key_id) || historicalName || keys.get(row.key_id) || '未命名密钥');
    const model = row.model || '';
    models.set(model,model || unknownUsageModel);
  };
  for (const row of usageRows) {
    for (const model of row.models?.length ? row.models : [row]) add({...model,key_id:row.key_id,key_name:row.key_name});
  }
  for (const row of rows) add(row);
  const ordered = values => new Map([...values].sort(([id,a],[other,b]) => a.localeCompare(b,'zh-CN') || id.localeCompare(other,'zh-CN')));
  return { rows, buckets, hourly:timeline?.granularity === 'hour', unavailable:new Set(timeline?.unavailable_buckets || []),
    indexes:new Map(buckets.map((time,i) => [time,i])),
    names:{key:ordered(keys),model:ordered(models)} };
}

function trendSeries(index, mode, selected) {
  const points = new Map();
  for (const row of index.rows) {
    const model = row.model || '';
    if (selected !== null && selected !== (mode === 'key' ? model : row.key_id)) continue;
    const i = index.indexes.get(row.time), count = tokenInteger(row.total_tokens);
    if (i === undefined || count <= 0n) continue;
    const id = mode === 'key' ? row.key_id : model;
    if (!points.has(id)) points.set(id,new Map());
    const values = points.get(id);
    values.set(i,(values.get(i) || 0n) + count);
  }
  return [...index.names[mode]].flatMap(([id,name],i) => points.has(id) ? [{
    name, values:points.get(id), color:trendColor(i)
  }] : []);
}

function trendTime(time, hourly, full = false) {
  if (!hourly) return full ? time : time.slice(5);
  if (!full) return time.slice(11,16);
  const zone = time.slice(19);
  return `${time.slice(0,10)} ${time.slice(11,16)} · UTC${zone === 'Z' ? '+00:00' : zone}`;
}

function usageTrendPlot(index, series, title) {
  const frame = el('div',null,'trend-frame');
  if (!series.length || !index.buckets.length) {
    const message = index.unavailable.size === index.buckets.length && index.unavailable.size
       ? '这段时间的小时记录不完整，暂无法绘图。日用量仍可在统计表查看。' : '所选范围内暂无已计量的 Token 用量';
    frame.append(el('p',message,'chart-empty'));
    return frame;
  }
  const {buckets,hourly,unavailable} = index, last = buckets.length - 1;
  const multiDay = hourly && buckets[0].slice(0,10) !== buckets[last].slice(0,10);
  const labels = el('div',null,'trend-axis-y'), dates = el('div',null,'trend-axis-x');
  labels.setAttribute('aria-hidden','true'); dates.setAttribute('aria-hidden','true');
  const graph = el('div',null,'trend-graph');
  graph.tabIndex = 0;
  graph.setAttribute('role','group');
  graph.setAttribute('aria-label',`${title}，用左右方向键查看用量`);
  const svg = chartSVG('svg',{viewBox:'0 0 1000 200',preserveAspectRatio:'none','aria-hidden':'true'});
  let peak = 0;
  for (const {values} of series) for (const value of values.values()) peak = Math.max(peak,Number(value));
  const step = trendStep(peak), ticks = Math.ceil(peak / step), ceiling = ticks * step;
  const x = i => last ? 1000 * i / last : 500;
  const y = count => 200 * (1 - Number(count) / ceiling);
  for (let j = 0; j <= ticks; j++) {
    const value = step * j, pos = y(value);
    svg.append(chartSVG('line',{x1:0,x2:1000,y1:pos,y2:pos,class:'trend-gridline'}));
    const tick = el('span',trendTick.format(value));
    tick.style.top = `${pos / 2}%`;
    labels.append(tick);
  }
  const intervals = Math.min(last,multiDay ? 6 : 4);
  for (let j = 0; j <= intervals; j++) {
    const i = intervals ? Math.round(last * j / intervals) : 0;
    const time = buckets[i];
    const tick = el('span',multiDay ? `${time.slice(5,10)} ${time.slice(11,16)}` : trendTime(time,hourly));
    tick.style.left = `${x(i) / 10}%`;
    if (last && i === 0) tick.className = 'first';
    if (last && i === last) tick.className = 'last';
    dates.append(tick);
  }
  const legend = el('ul',null,'trend-legend');
  const ordinates = series.map(({values}) => buckets.map((time,i) => unavailable.has(time) ? null : y(values.get(i) || 0n)/200));
  const pins = series.map(({color},j) => {
    const line = ordinates[j];
    let points = [], path = '';
    function flush() {
      if (points.length > 1) path += trendLine(points);
      else if (points.length === 1) {
        const dot = el('span',null,'trend-pin');
        const [dx,dy] = points[0];
        dot.style.left = `${dx/10}%`; dot.style.top = `${dy/2}%`; dot.style.background = color;
        graph.append(dot);
      }
      points = [];
    }
    line.forEach((value,i) => { if (value === null) flush(); else points.push([x(i),value*200]); });
    flush();
    if (path) svg.append(chartSVG('path',{d:path,stroke:color,class:'trend-line'}));
    const item = el('li');
    const swatch = el('span',null,'trend-dot'); swatch.style.background = color;
    item.append(swatch,el('span',series[j].name)); legend.append(item);
    const pin = el('span',null,'trend-pin'); pin.style.background = color; pin.hidden = true;
    return pin;
  });
  const marker = el('div',null,'trend-marker'); marker.hidden = true;
  const tooltip = el('div',null,'trend-tooltip'); tooltip.hidden = true;
  const live = el('span',null,'sr-only'); live.setAttribute('aria-live','polite');
  let active = -1, activeHits = '', pinned = false;
  const all = series.map((_,j) => j);
  function show(i, hits = all, announce = false) {
    const hitKey = hits.join(',');
    if (i === active && hitKey === activeHits && !announce) return;
    active = i; activeHits = hitKey;
    const date = trendTime(buckets[i],hourly,true);
    const position = x(i) / 10;
    marker.style.left = `${position}%`; marker.hidden = false;
    tooltip.replaceChildren(el('strong',date));
    const spoken = [date];
    pins.forEach(pin => { pin.hidden = true; });
    if (unavailable.has(buckets[i])) {
      tooltip.append(el('p','此时段没有小时明细'));
      spoken.push('此时段没有小时明细');
      hits = [];
    }
    hits.forEach(j => {
      const {name,values,color} = series[j];
      const count = values.get(i) || 0n, value = `${groupedInteger(count)} Token`;
      const row = el('div',null,'trend-tooltip-row');
      const swatch = el('span',null,'trend-dot'); swatch.style.background = color;
      row.append(swatch,el('span',name),el('b',value)); tooltip.append(row);
      pins[j].style.left = `${position}%`;
      pins[j].style.top = `${y(count) / 2}%`; pins[j].hidden = false;
      if (announce) spoken.push(`${name}：${value}`);
    });
    tooltip.hidden = false;
    const w = graph.clientWidth, tw = tooltip.offsetWidth, px = w * position / 100;
    tooltip.style.left = `${Math.max(0,Math.min(w - tw,px + (px + tw + 12 <= w ? 12 : -tw - 12)))}px`;
    if (announce) live.textContent = spoken.join('，');
  }
  function hide() {
    active = -1; pinned = false; marker.hidden = tooltip.hidden = true;
    pins.forEach(pin => { pin.hidden = true; });
  }
  function pointAt(event, radius) {
    const bounds = graph.getBoundingClientRect();
    if (!bounds.width || !bounds.height) return null;
    const px = event.clientX - bounds.left, py = event.clientY - bounds.top;
    const i = Math.max(0,Math.min(last,Math.round(last * px / bounds.width)));
    if (unavailable.has(buckets[i])) return null;
    const hits = trendHitSeries(ordinates,px,py,bounds.width,bounds.height,radius);
    return hits.length ? {i,hits} : null;
  }
  graph.addEventListener('pointermove',event => {
    if (event.pointerType === 'touch' || tooltip.contains(event.target)) return;
    const point = pointAt(event,7);
    if (point) show(point.i,point.hits);
    else hide();
  });
  graph.addEventListener('pointerleave',() => { if (!pinned) hide(); });
  graph.addEventListener('click',event => {
    if (tooltip.contains(event.target)) return;
    const point = pointAt(event,event.pointerType === 'touch' ? 14 : 7);
    if (point) { pinned = true; show(point.i,point.hits); }
    else hide();
  });
  graph.addEventListener('focus',() => { if (active < 0 && graph.matches(':focus-visible')) show(0,all,true); });
  graph.addEventListener('blur',hide);
  graph.addEventListener('keydown',event => {
    if (event.key === 'Escape') { hide(); return; }
    const targets = {ArrowLeft:Math.max(0,active-1),ArrowRight:Math.min(last,active+1),Home:0,End:last};
    if (!Object.hasOwn(targets,event.key)) return;
    event.preventDefault(); show(targets[event.key],all,true);
  });
  graph.prepend(svg);
  graph.append(marker,...pins,tooltip,live);
  frame.append(labels,graph,dates,legend);
  return frame;
}

function usageTrendPanel(index, mode, filter, onFilter) {
  const byKey = mode === 'key', title = byKey ? '密钥 Token 用量' : '模型 Token 用量';
  const box = panel(title);
  box.classList.add('chart-panel');
  const caption = index.hourly ? '按小时统计 · 网关本地时间' : '按日期统计 · 网关本地时间';
  box.append(el('p',caption + (index.unavailable.size ? ' · 空白时段无小时明细' : ''),'chart-caption muted'));
  const content = el('div');
  function draw(selected) {
    content.replaceChildren(usageTrendPlot(index,trendSeries(index,mode,selected),title));
    onFilter?.(selected);
  }
  if (onFilter) {
    const choices = [...index.names[byKey ? 'model' : 'key']];
    const options = [[ '', byKey ? '全部模型' : '全部密钥' ], ...choices.map(([,name],i) => [String(i),name])];
    const selected = choices.findIndex(([id]) => id === filter);
    const control = el('label',null,'trend-filter');
    const input = select(options,selected < 0 ? '' : String(selected));
    control.append(el('span',byKey ? '按模型筛选' : '按密钥筛选'),input);
    box.firstElementChild.append(control);
    input.addEventListener('change',() => {
      const next = input.value === '' ? null : choices[Number(input.value)][0];
      state.usageTrendFilters[mode] = next;
      draw(next);
    });
    draw(selected < 0 ? null : filter);
  } else draw(null);
  box.append(content);
  return box;
}
