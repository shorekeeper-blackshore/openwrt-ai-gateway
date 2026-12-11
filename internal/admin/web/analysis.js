'use strict';

(() => {
  const format = 'ai-gateway-request-logs';
  const groupLimit = 100;
  const numberFormat = new Intl.NumberFormat('zh-CN');
  const decimal = /^(0|[1-9]\d{0,18})$/;
  const positiveID = /^[1-9]\d{0,19}$/;
  const tokenString = value => typeof value === 'string' && decimal.test(value);
  const { token, percent, usageTable, logFilters, logPage, hideBubble } = window.UsageDisplay;

  async function* readLines(file, signal) {
    const reader = file.stream().getReader();
    const decoder = new TextDecoder('utf-8', { fatal: true });
    const cancel = () => { reader.cancel().catch(() => {}); };
    signal.addEventListener('abort', cancel, { once: true });
    let pending = '';
    try {
      while (true) {
        signal.throwIfAborted();
        const { value, done } = await reader.read();
        signal.throwIfAborted();
        const text = pending + decoder.decode(value, { stream: !done });
        let start = 0;
        for (let end = text.indexOf('\n'); end !== -1; end = text.indexOf('\n', start)) {
          yield text.slice(start, end);
          start = end + 1;
        }
        pending = text.slice(start);
        if (pending.length > 8 * 1024 * 1024) throw new Error('日志记录过长');
        if (done) break;
      }
      if (pending) yield pending;
    } finally {
      signal.removeEventListener('abort', cancel);
      cancel();
      reader.releaseLock();
    }
  }

  function validateRow(row) {
    if (!row || typeof row.id !== 'string' || !positiveID.test(row.id) || typeof row.time !== 'string' ||
        !/^\d{4}-\d{2}-\d{2}T/.test(row.time) || !Number.isFinite(Date.parse(row.time)) ||
        typeof row.key_id !== 'string' || typeof row.key_name !== 'string' || typeof row.model !== 'string' ||
        typeof row.usage_known !== 'boolean' || !Number.isSafeInteger(row.status) ||
        !Number.isSafeInteger(row.duration_ms) || row.duration_ms < 0 ||
        ![row.channel, row.ip, row.protocol, row.downstream_reasoning, row.upstream_reasoning]
          .every(value => value === undefined || typeof value === 'string') ||
        (row.cached_input_tokens !== undefined && !tokenString(row.cached_input_tokens)) ||
        ![row.input_tokens, row.output_tokens, row.total_tokens].every(tokenString)) {
      throw new Error('日志记录字段不完整或无效');
    }
  }

  async function processFile(file, signal, add) {
    let source;
    let upstreamReasoningFromResponse = false;
    let count = 0;
    let lastID = 0n;
    let complete = false;
    for await (const line of readLines(file, signal)) {
      const row = JSON.parse(line);
      if (!source) {
        if (!row || row.format !== format || row.version !== 1 ||
            typeof row.source_id !== 'string' || !/^[0-9a-f]{32}$/.test(row.source_id)) {
          throw new Error('日志格式或版本无效');
        }
        source = row.source_id;
        upstreamReasoningFromResponse = row.upstream_reasoning_source === 'response';
        continue;
      }
      if (complete) throw new Error('日志结束标记后仍有内容');
      if (row?.end === true) {
        if (row.rows !== count) throw new Error('日志记录数不符');
        complete = true;
        continue;
      }
      validateRow(row);
      const id = BigInt(row.id);
      if (id <= lastID) throw new Error('日志记录编号顺序无效');
      lastID = id;
      count++;
      if (add) {
        if (!upstreamReasoningFromResponse) delete row.upstream_reasoning;
        add(source, id, row);
      }
    }
    if (!complete) throw new Error('日志文件不完整');
  }

  function counters() {
    return { requests: 0, unknown: 0, input: 0n, output: 0n, total: 0n, cached: null, cacheInput: 0n };
  }

  function newAnalysis() {
    return {
      seen: new Map(), duplicates: 0, failures: 0, duration: 0n, from: '', to: '',
      total: counters(), days: new Map(), models: new Map(), keys: new Map(), statuses: new Map(),
    };
  }

  function addRecord(group, tokens) {
    group.requests++;
    if (!tokens) {
      group.unknown++;
      return;
    }
    group.input += tokens.input;
    group.output += tokens.output;
    group.total += tokens.total;
    if (tokens.cached !== null) {
      group.cached = (group.cached ?? 0n) + tokens.cached;
      group.cacheInput += tokens.input;
    }
  }

  function addGroup(map, groupID, label, tokens) {
    let group = map.get(groupID);
    if (!group) {
      group = { label, ...counters() };
      map.set(groupID, group);
    }
    addRecord(group, tokens);
    return group;
  }

  function addDetail(group, id, label, tokens) {
    group.details ??= new Map();
    return addGroup(group.details, id, label, tokens);
  }

  function requestTokens(row) {
    if (!row.usage_known) return null;
    const input = BigInt(row.input_tokens);
    const cached = row.cached_input_tokens === undefined ? null : BigInt(row.cached_input_tokens);
    return {
      input, output: BigInt(row.output_tokens), total: BigInt(row.total_tokens),
      cached: cached !== null && cached <= input ? cached : null,
    };
  }

  // Keep contiguous IDs as ranges so large overlapping downloads need little deduplication memory.
  function markSeen(ranges, id) {
    let lo = 0;
    let hi = ranges.length;
    while (lo < hi) {
      const mid = Math.floor((lo + hi) / 2);
      if (ranges[mid].last < id) lo = mid + 1;
      else hi = mid;
    }
    const previous = ranges[lo - 1];
    const next = ranges[lo];
    if (next && next.first <= id) return true;
    if (previous && previous.last + 1n === id) {
      previous.last = id;
      if (next && id + 1n === next.first) {
        previous.last = next.last;
        ranges.splice(lo, 1);
      }
    } else if (next && id + 1n === next.first) {
      next.first = id;
    } else {
      ranges.splice(lo, 0, { first: id, last: id });
    }
    return false;
  }

  function addRow(result, newLogs, source, id, row) {
    let seen = result.seen.get(source);
    if (!seen) {
      seen = [];
      result.seen.set(source, seen);
    }
    if (markSeen(seen, id)) {
      result.duplicates++;
      return;
    }
    const time = Date.parse(row.time);
    const timestamp = new Date(time).toISOString();
    const day = timestamp.slice(0, 10);
    const keyID = `${source}:${row.key_id}`;
    const key = row.key_name || row.key_id || '（未记录密钥）';
    const keyLabel = row.key_name && row.key_id ? `${key} (${row.key_id})` : key;
    const model = row.model || '未知模型';
    const status = row.status ? String(row.status) : '（未记录状态）';
    const tokens = requestTokens(row);
    newLogs.push({
      time, keyID, keyLabel,
      row: {
        time: row.time, key_id: row.key_id, key_name: row.key_name, model: row.model,
        channel: row.channel ?? '', ip: row.ip ?? '', protocol: row.protocol ?? '', status: row.status,
        downstream_reasoning: row.downstream_reasoning, upstream_reasoning: row.upstream_reasoning,
        usage_known: row.usage_known, input_tokens: row.input_tokens, output_tokens: row.output_tokens,
        total_tokens: row.total_tokens, cached_input_tokens: tokens?.cached?.toString(), duration_ms: row.duration_ms,
      },
    });
    if (!result.from || timestamp < result.from) result.from = timestamp;
    if (!result.to || timestamp > result.to) result.to = timestamp;
    if (row.status >= 400) result.failures++;
    result.duration += BigInt(row.duration_ms);
    addRecord(result.total, tokens);
    addGroup(result.days, day, day, tokens);
    const modelGroup = addGroup(result.models, row.model, model, tokens);
    const keyGroup = addGroup(result.keys, keyID, key, tokens);
    const keyDetail = addDetail(modelGroup, keyID, key, tokens);
    keyGroup.keyID = keyDetail.keyID = row.key_id;
    addDetail(keyGroup, row.model, model, tokens);
    addGroup(result.statuses, row.status, status, tokens);
  }

  const fileInput = document.getElementById('log-files');
  const status = document.getElementById('status');
  const results = document.getElementById('results');
  const formatNumber = value => numberFormat.format(value);
  let activeImport = null;
  let analysis = newAnalysis();
  let logs = [];
  const expandedUsage = {key: new Set(), model: new Set()};
  const initialLogView = () => ({key: '', model: '', channel: '', status: '', limit: 20, page: 1});
  let logView = initialLogView();

  function element(tag, text, className) {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    if (className) node.className = className;
    return node;
  }

  function panelHeading(title) {
    const toolbar = element('div', undefined, 'toolbar');
    toolbar.append(element('h2', title));
    return toolbar;
  }

  function setStatus(message, error = false) {
    status.textContent = message;
    status.toggleAttribute('data-error', error);
  }

  function reset() {
    activeImport?.abort();
    activeImport = null;
    analysis = newAnalysis();
    logs = [];
    logView = initialLogView();
    expandedUsage.key.clear();
    expandedUsage.model.clear();
    hideBubble();
    fileInput.value = '';
    fileInput.disabled = false;
    results.replaceChildren();
    results.hidden = true;
    setStatus('尚未导入日志。');
  }

  function summary(result) {
    const { total } = result;
    const average = total.requests ? `${formatNumber(result.duration / BigInt(total.requests))} ms` : '—';
    const entries = [
      ['请求数', formatNumber(total.requests)], ['失败请求', formatNumber(result.failures)],
      ['用量未知', formatNumber(total.unknown)], ['输入 Token', token(total.input)],
      ['缓存命中', token(total.cached)], ['缓存命中率', percent(total.cached, total.cacheInput)],
      ['输出 Token', token(total.output)], ['合计 Token', token(total.total)],
      ['平均耗时', average], ['重复记录', formatNumber(result.duplicates)],
    ];
    const box = element('section', undefined, 'panel');
    box.append(panelHeading('统计概览'));
    if (result.from) box.append(element('p', `时间范围（UTC） ${result.from} 至 ${result.to}`, 'muted analysis-summary-range'));
    const list = element('div', undefined, 'cards analysis-summary');
    for (const [label, value] of entries) {
      const card = element('div', undefined, 'metric');
      const amount = element('strong');
      amount.append(value);
      card.append(element('span', label, 'muted'), amount);
      list.append(card);
    }
    box.append(list);
    return box;
  }

  const usageHeadings = ['请求', '用量未知', '输入 Token', '缓存命中', '缓存命中率', '输出 Token', '合计 Token'];

  function makeTable(label, headings, className) {
    const scroll = element('div', undefined, 'table-wrap');
    scroll.tabIndex = 0;
    scroll.setAttribute('role', 'region');
    scroll.setAttribute('aria-label', label);
    const table = element('table', undefined, className);
    const head = table.createTHead().insertRow();
    for (const heading of headings) {
      const cell = element('th', heading);
      cell.scope = 'col';
      head.append(cell);
    }
    const body = table.createTBody();
    scroll.append(table);
    return { scroll, body };
  }

  const groupOrder = (a, b) => b.requests - a.requests || a.label.localeCompare(b.label);

  function appendUsageRow(body, row, label = row.label) {
    const tr = body.insertRow();
    for (const value of [label, formatNumber(row.requests), formatNumber(row.unknown), token(row.input),
      token(row.cached), percent(row.cached, row.cacheInput), token(row.output), token(row.total)]) {
      tr.insertCell().append(value);
    }
    return tr;
  }

  function usageMetrics(group) {
    return {
      requests: group.requests, unknown_requests: group.unknown,
      input_tokens: group.input, output_tokens: group.output, total_tokens: group.total,
      cached_input_tokens: group.cached, cache_eligible_input_tokens: group.cacheInput,
    };
  }

  function groupedUsage(title, groups, mode) {
    const box = element('section', undefined, 'panel');
    const row = group => ({name: group.label, keyID: group.keyID, metrics: usageMetrics(group)});
    const items = [...groups.entries()].sort((a, b) => groupOrder(a[1], b[1])).map(([id, group]) => ({
      id, ...row(group), children: [...group.details.entries()]
        .sort((a, b) => groupOrder(a[1], b[1])).map(([id, child]) => ({id, ...row(child)})),
    }));
    box.append(panelHeading(title), usageTable(items, mode, {expanded: expandedUsage[mode], limit: groupLimit}));
    return box;
  }

  function breakdown(title, firstColumn, groups, order = groupOrder) {
    const box = element('section', undefined, 'panel');
    const rows = Array.from(groups.values()).sort(order);
    box.append(panelHeading(title));
    if (rows.length > groupLimit) {
      box.append(element('p', `显示 ${formatNumber(rows.length)} 组中的前 ${groupLimit} 组。`, 'muted analysis-table-note'));
    }
    const { scroll, body } = makeTable(title, [firstColumn, ...usageHeadings]);
    for (const row of rows.slice(0, groupLimit)) appendUsageRow(body, row);
    box.append(scroll);
    return box;
  }

  const optionValue = value => `v:${value}`;
  const sortedOptions = values => [...values.entries()].sort((a, b) => a[1].localeCompare(b[1], 'zh-CN'));

  function requestLogs(entries) {
    const section = element('section', undefined, 'panel');
    section.append(panelHeading('请求日志'));
    const values = { key: new Map(), model: new Map(), channel: new Map(), status: new Map() };
    const recordKey = ({keyID}) => optionValue(keyID);
    const recordModel = ({row}) => optionValue(row.model);
    const recordChannel = ({row}) => optionValue(row.channel);
    const recordStatus = ({row}) => optionValue(row.status);
    for (const record of entries) {
      const { keyLabel, row } = record;
      values.key.set(recordKey(record), keyLabel);
      values.model.set(recordModel(record), row.model || '（未记录模型）');
      values.channel.set(recordChannel(record), row.channel || '（未记录渠道）');
      values.status.set(recordStatus(record), row.status ? String(row.status) : '（未记录状态）');
    }
    const content = element('div');
    let matches = entries;

    function renderPage() {
      hideBubble();
      const { limit } = logView;
      const pages = Math.max(1, Math.ceil(matches.length / limit));
      const page = Math.min(logView.page, pages);
      logView.page = page;
      const start = (page - 1) * limit;
      content.replaceChildren(logPage({
        rows: matches.slice(start, start + limit).map(({row}) => row), page, pages, total: matches.length,
        hasPrevious: page > 1, hasNext: page < pages,
        onPrevious: () => { if (page > 1) { logView.page = page - 1; renderPage(); } },
        onNext: () => { if (page < pages) { logView.page = page + 1; renderPage(); } },
      }));
    }

    function applyFilters() {
      const { key, model, channel, status } = logView;
      matches = key || model || channel || status ? entries.filter(record =>
        (!key || recordKey(record) === key) && (!model || recordModel(record) === model) &&
        (!channel || recordChannel(record) === channel) && (!status || recordStatus(record) === status)) : entries;
      renderPage();
    }

    section.append(logFilters({
      keys: sortedOptions(values.key), models: sortedOptions(values.model), channels: sortedOptions(values.channel),
      statuses: sortedOptions(values.status), ...logView,
      onApply: filters => { logView = {...filters, page: 1}; applyFilters(); },
    }), content);
    applyFilters();
    return section;
  }

  async function importFiles() {
    const files = Array.from(fileInput.files);
    if (files.length === 0 || activeImport) return;
    fileInput.value = '';
    fileInput.disabled = true;
    const run = new AbortController();
    activeImport = run;
    const { signal } = run;
    // Keep prior results available if this batch cannot be merged completely.
    const result = structuredClone(analysis);
    const newLogs = [];
    let imported = 0;
    let failed = 0;
    for (const file of files) {
      setStatus(`正在读取 ${imported + failed + 1} / ${files.length}…`);
      // Check the end marker before adding anything from this file.
      try {
        await processFile(file, signal);
      } catch {
        if (signal.aborted) return;
        failed++;
        continue;
      }
      if (signal.aborted) return;
      try {
        await processFile(file, signal, (source, id, row) => addRow(result, newLogs, source, id, row));
      } catch {
        if (signal.aborted) return;
        activeImport = null;
        fileInput.disabled = false;
        setStatus('合并时读取失败，请重新选择文件。', true);
        return;
      }
      if (signal.aborted) return;
      imported++;
    }
    activeImport = null;
    fileInput.disabled = false;
    if (!imported) {
      setStatus('没有可分析的日志。请选择由管理控制台下载的有效 NDJSON。', true);
      return;
    }
    analysis = result;
    if (newLogs.length) logs = logs.concat(newLogs).sort((a, b) => b.time - a.time);
    const message = `本次导入 ${imported} 个文件，累计 ${formatNumber(result.total.requests)} 条请求。`;
    setStatus(failed ? `${message} 已跳过 ${failed} 个无效或无法读取的文件。` : message, failed > 0);
    hideBubble();
    results.replaceChildren(summary(result));
    if (result.total.requests) {
      results.append(groupedUsage('按密钥统计', result.keys, 'key'), groupedUsage('按模型统计', result.models, 'model'),
        breakdown('按日期（UTC）', '日期', result.days, (a, b) => b.label.localeCompare(a.label)),
        breakdown('按 HTTP 状态', '状态', result.statuses), requestLogs(logs));
    }
    results.hidden = false;
  }

  fileInput.addEventListener('change', importFiles);
  document.getElementById('clear').addEventListener('click', reset);
  window.addEventListener('pagehide', reset);
})();
