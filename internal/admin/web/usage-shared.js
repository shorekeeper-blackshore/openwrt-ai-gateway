(() => {
  'use strict';

  const units = ['M', 'B', 'T', 'P', 'E', 'Z', 'Y'];
  const requiredMetrics = ['requests', 'unknown_requests', 'input_tokens', 'output_tokens', 'total_tokens'];
  const cacheMetrics = ['cached_input_tokens', 'cache_eligible_input_tokens'];
  const exactFields = new Set([...requiredMetrics, ...cacheMetrics, 'token_limit', 'duration_ms']);
  const integer = value => BigInt(value ?? 0);
  const grouped = value => integer(value).toLocaleString('zh-CN');

  function parseJSON(text) {
    // Match complete JSON strings so token-like text inside a value is never rewritten.
    const members = /"(?:[^"\\]|\\.)*"(?:\s*:\s*(-?\d+)(?=\s*[,}]))?/g;
    return JSON.parse(text.replace(members, (match, rawInteger) => {
      if (rawInteger === undefined || Number.isSafeInteger(Number(rawInteger))) return match;
      const key = JSON.parse(match.slice(0, match.lastIndexOf(':')));
      return exactFields.has(key) ? `${match.slice(0, -rawInteger.length)}"${rawInteger}"` : match;
    }));
  }

  function token(value) {
    if (value == null) return '—';
    const quantity = integer(value);
    const negative = quantity < 0n;
    const magnitude = negative ? -quantity : quantity;
    let size = 1_000_000n;
    if (magnitude < size) return grouped(quantity);
    for (const unit of units) {
      const hundredths = (magnitude * 100n + size / 2n) / size;
      if (hundredths < 100_000n || unit === 'Y') {
        const fraction = String(hundredths % 100n).padStart(2, '0');
        const trigger = document.createElement('button');
        trigger.type = 'button';
        trigger.className = 'token-number';
        trigger.textContent = `${negative ? '-' : ''}${hundredths / 100n}.${fraction}${unit}`;
        trigger.dataset.tokenExact = grouped(quantity);
        trigger.setAttribute('aria-label', trigger.dataset.tokenExact);
        return trigger;
      }
      size *= 1_000n;
    }
  }

  function percent(numerator, denominator) {
    const base = integer(denominator);
    if (numerator == null || base <= 0n) return '—';
    const tenths = (integer(numerator) * 1_000n + base / 2n) / base;
    return `${tenths / 10n}.${tenths % 10n}%`;
  }

  function totals(rows) {
    const summary = Object.fromEntries(requiredMetrics.map(key => [key, 0n]));
    for (const row of rows) {
      for (const key of requiredMetrics) summary[key] += integer(row[key]);
      for (const key of cacheMetrics) {
        if (row[key] != null) summary[key] = integer(summary[key]) + integer(row[key]);
      }
    }
    return summary;
  }

  const protocols = {
    openai_chat:'OpenAI Chat', chat:'OpenAI Chat', openai_responses:'OpenAI Responses',
    responses:'OpenAI Responses', anthropic_messages:'Anthropic Messages', anthropic:'Anthropic', gemini:'Gemini'
  };
  const reasoning = value => value === 'unspecified' ? '未指定' : value === 'unknown' ? '未知' : value || '—';
  const reasoningDiagnostics = row => {
    if (!row.reasoning_auto && row.reasoning_budget == null) return reasoning(row.downstream_reasoning);
    const budget = row.reasoning_auto ? '动态预算 (-1)' : `${grouped(row.reasoning_budget)} tokens`;
    const ratio = Number.isFinite(row.reasoning_ratio) ? `（占输出 ${groupedPercent.format(row.reasoning_ratio)}）` : '';
    const mapping = row.reasoning_mapped ? ` → ${row.reasoning_mapped}` : '';
    return budget + ratio + mapping;
  };
  const groupedPercent = new Intl.NumberFormat('zh-CN', {style: 'percent', maximumFractionDigits: 2});
  const logHeadings = Object.freeze(['时间', '请求 ID', 'IP', '密钥', '模型', '上游渠道', '协议', '下游思考等级', '上游返回思考等级', '状态', '输入 Token', '缓存命中', '输出 Token', '合计 Token', '耗时(ms)', '上游 HTTP 状态']);
  function logCells(row) {
    const usage = value => row.usage_known ? token(value ?? 0) : '未知';
    const protocol = Object.hasOwn(protocols, row.protocol) ? protocols[row.protocol] : row.protocol;
    return [row.time, row.request_id || '—', row.ip, row.key_name || row.key_id, row.model || '—', row.channel || '—',
      protocol || '—', reasoningDiagnostics(row), row.upstream_reasoning || '未报告', row.status,
      usage(row.input_tokens), row.usage_known ? token(row.cached_input_tokens) : '未知',
      usage(row.output_tokens), usage(row.total_tokens), grouped(row.duration_ms), row.upstream_status || '—'];
  }

  function element(tag, text, className) {
    const node = document.createElement(tag);
    if (text != null) node.textContent = text;
    if (className) node.className = className;
    return node;
  }

  function makeTable(headings, label, className) {
    const wrapper = element('div', null, 'table-wrap usage-table-wrap');
    const table = element('table', null, className);
    table.setAttribute('aria-label', label);
    const row = table.createTHead().insertRow();
    for (const heading of headings) {
      const cell = element('th', heading);
      cell.scope = 'col';
      row.append(cell);
    }
    wrapper.append(table);
    return {wrapper, body: table.createTBody()};
  }

  function appendRow(body, values) {
    const row = body.insertRow();
    for (const value of values) row.insertCell().append(value ?? '—');
    return row;
  }

  function noticeRow(body, text, columns) {
    const cell = appendRow(body, [text]).cells[0];
    cell.colSpan = columns;
    cell.className = 'empty';
    return cell.parentElement;
  }

  function metricCells(row) {
    return [grouped(row.requests), token(row.input_tokens ?? 0), token(row.cached_input_tokens),
      percent(row.cached_input_tokens, row.cache_eligible_input_tokens), token(row.output_tokens ?? 0),
      token(row.total_tokens ?? 0), grouped(row.unknown_requests)];
  }

  function visibleUsageRows(rows, limit, models) {
    if (!models) return rows.slice(0, limit);
    const unknown = rows.filter(row => row.id === '');
    const known = rows.filter(row => row.id !== '');
    return [...known.slice(0, Math.max(0, limit - unknown.length)), ...unknown.slice(0, limit)];
  }

  function usageTable(groups, mode, {expanded = new Set(), limit = Infinity, showKeyID = true} = {}) {
    const byKey = mode === 'key';
    const headings = [byKey ? '密钥名称 / 模型' : '模型 / 密钥名称', ...(showKeyID ? ['密钥 ID'] : []), '请求', '输入 Token',
      '缓存命中', '缓存命中率', '输出 Token', '合计 Token', '用量未知请求'];
    const {wrapper, body} = makeTable(headings, byKey ? '按密钥统计' : '按模型统计', 'usage-table');
    if (!groups.length) noticeRow(body, '暂无用量数据', headings.length);
    for (const group of visibleUsageRows(groups, limit, !byKey)) {
      const hasChildren = Boolean(group.children?.length);
      const toggle = hasChildren ? element('button', '', 'usage-expand') : null;
      const row = appendRow(body, [toggle || group.name, ...(showKeyID ? [group.keyID || '—'] : []), ...metricCells(group.metrics)]);
      if (!toggle) continue;
      toggle.type = 'button';
      let detailRows = [];
      function renderExpansion() {
        const open = expanded.has(group.id);
        toggle.textContent = `${open ? '▾' : '▸'} ${group.name}`;
        toggle.setAttribute('aria-expanded', String(open));
        if (!open) {
          detailRows.forEach(detail => detail.remove());
          detailRows = [];
          return;
        }
        let previous = row;
        for (const child of visibleUsageRows(group.children, limit, byKey)) {
          const name = element('span', `└ ${child.name}`, 'usage-child');
          const detail = appendRow(body, [name, ...(showKeyID ? [child.keyID || '—'] : []), ...metricCells(child.metrics)]);
          previous.after(detail);
          detailRows.push(detail);
          previous = detail;
        }
        if (group.children.length > limit) {
          const note = noticeRow(body, `此组显示前 ${grouped(limit)} 项，共 ${grouped(group.children.length)} 项。`, headings.length);
          previous.after(note);
          detailRows.push(note);
        }
      }
      toggle.addEventListener('click', () => {
        hideBubble();
        if (expanded.has(group.id)) expanded.delete(group.id);
        else expanded.add(group.id);
        renderExpansion();
      });
      renderExpansion();
    }
    if (groups.length > limit) {
      noticeRow(body, `显示前 ${grouped(limit)} 项，共 ${grouped(groups.length)} 项。`, headings.length);
    }
    return wrapper;
  }

  function filterSelect(label, choices, current) {
    const select = element('select');
    select.setAttribute('aria-label', label);
    for (const [value, text] of choices) {
      const option = element('option', text);
      option.value = value;
      select.append(option);
    }
    select.value = current;
    return select;
  }

  const exceptionDirection = row => row.direction === 'downstream' ? 'downstream' : 'upstream';
  const exceptionDirections = [['upstream', '上游'], ['downstream', '下游']];
  const exceptionDirectionLabel = row => exceptionDirection(row) === 'downstream' ? '下游' : '上游';

  function logFilters({keys, models, channels, key = '', model = '', channel = '', limit = 20,
    onApply, statuses, status = '', stages, stage = '', upstreamStatuses, upstreamStatus = '',
    directions, direction = ''}) {
    const form = element('form', null, 'filters usage-log-filters');
    function filter(label, all, choices, current) {
      const options = [['', all], ...choices];
      if (current && !options.some(([value]) => value === current)) options.push([current, current]);
      const select = filterSelect(label, options, current);
      form.append(select);
      return select;
    }
    const keyInput = filter('密钥筛选', '全部密钥', keys, key);
    const modelInput = filter('模型筛选', '全部模型', models, model);
    const channelInput = filter('上游渠道筛选', '全部上游渠道', channels, channel);
    const statusInput = statuses && filter('状态筛选', '全部状态', statuses, status);
    const directionInput = directions && filter('异常来源筛选', '全部异常来源', exceptionDirections, direction);
    const stageInput = stages && filter('异常阶段筛选', '全部异常阶段', stages, stage);
    const upstreamStatusInput = upstreamStatuses && filter('上游 HTTP 状态筛选', '全部上游 HTTP 状态', upstreamStatuses, upstreamStatus);
    const pageSize = filterSelect('每页条数', [20, 50, 100].map(n => [String(n), `${n} 条/页`]), String(limit));
    const apply = element('button', '筛选', 'primary');
    apply.type = 'submit';
    form.append(pageSize, apply);
    form.addEventListener('submit', event => {
      event.preventDefault();
      onApply({key: keyInput.value, model: modelInput.value, channel: channelInput.value,
        status: statusInput?.value ?? '', stage: stageInput?.value ?? '',
        upstreamStatus: upstreamStatusInput?.value ?? '', direction: directionInput?.value ?? '', limit: Number(pageSize.value)});
    });
    return form;
  }

  function logPage({rows, page, hasPrevious, hasNext, onPrevious, onNext, total, pages, exceptions = false}) {
    const content = element('div');
    const {wrapper, body} = exceptions
      ? makeTable(exceptionHeadings, '异常日志', 'exception-table')
      : makeTable(logHeadings, '请求日志', 'log-table');
    for (const row of rows) {
      if (exceptions) appendException(body, row);
      else appendRow(body, logCells(row));
    }
    if (!rows.length) {
      noticeRow(body, exceptions ? '没有符合条件的异常。' : '没有符合条件的请求。',
        exceptions ? exceptionHeadings.length : logHeadings.length);
    }
    const pager = element('div', null, 'pagination usage-log-pager');
    function pageButton(label, enabled, onClick) {
      const button = element('button', label);
      button.type = 'button';
      button.disabled = !enabled;
      button.addEventListener('click', onClick);
      return button;
    }
    const pageText = pages == null ? `第 ${page} 页` : `第 ${page} / ${pages} 页`;
    const position = element('span', total == null ? pageText : `${pageText}，共 ${grouped(total)} 条`);
    position.setAttribute('aria-live', 'polite');
    pager.append(pageButton('上一页', hasPrevious, onPrevious), position, pageButton('下一页', hasNext, onNext));
    content.append(wrapper, pager);
    return content;
  }

  const exceptionHeadings = ['时间', '来源', '密钥', '模型', '上游渠道', '异常阶段', '下游 HTTP 状态', '上游 HTTP 状态', '异常信息', '详情'];
  const shown = value => value === undefined || value === null || value === '' ? '—' : String(value);
  const upstreamStatusLabel = value => Number(value) ? String(value) : '未收到 HTTP 状态';
  function appendException(body, row) {
    const toggle = element('button', '查看详情');
    toggle.type = 'button';
    toggle.setAttribute('aria-expanded', 'false');
    const upstream = exceptionDirection(row) === 'upstream';
    const summary = appendRow(body, [shown(row.time), exceptionDirectionLabel(row), shown(row.key_name || row.key_id),
      shown(row.model), shown(row.channel), shown(row.stage), shown(row.status || null),
      upstream ? upstreamStatusLabel(row.upstream_status) : '—', shown(row.upstream_error), toggle]);
    summary.cells[8].className = 'exception-error';
    let detail;
    toggle.addEventListener('click', () => {
      if (detail) {
        detail.remove();
        detail = null;
        toggle.textContent = '查看详情';
        toggle.setAttribute('aria-expanded', 'false');
        return;
      }
      detail = element('tr');
      const cell = detail.insertCell();
      cell.colSpan = exceptionHeadings.length;
      cell.className = 'exception-detail';
      const fields = [
        ['请求 ID', row.request_id], ['上游请求 ID', row.upstream_request_id], ['客户端 IP', row.ip],
        ['密钥 ID', row.key_id], ['下游协议', row.protocol], ['下游 HTTP 状态', row.status || null],
        ['下游思考等级', row.downstream_reasoning], ['上游返回思考等级', row.upstream_reasoning],
        ['上游协议', row.upstream_protocol], ['上游模型', row.upstream_model], ['上游主机', row.upstream_host],
        ['流式请求', typeof row.stream === 'boolean' ? (row.stream ? '是' : '否') : null],
        ['耗时 (ms)', row.duration_ms], ['上游 Content-Type', row.upstream_content_type], ['详情', row.detail],
      ];
      const list = element('dl');
      for (const [label, value] of fields) list.append(element('dt', label), element('dd', shown(value)));
      cell.append(list);
      if (upstream) {
        cell.append(element('h3', row.upstream_body_truncated ? '上游响应正文（已截断）' : '上游响应正文'));
        if (row.upstream_body) {
          const pre = element('pre', row.upstream_body, 'exception-body');
          pre.tabIndex = 0;
          pre.setAttribute('aria-label', '上游响应正文');
          cell.append(pre);
        } else {
          cell.append(element('p', '未记录正文。', 'muted'));
        }
      }
      summary.after(detail);
      toggle.textContent = '收起详情';
      toggle.setAttribute('aria-expanded', 'true');
    });
  }

  let bubble;
  let activeTrigger;
  let pinned = false;
  const triggerFor = node => node instanceof Element ? node.closest('.token-number[data-token-exact]') : null;

  function hideBubble() {
    if (bubble) {
      bubble.hidden = true;
      bubble.textContent = '';
    }
    activeTrigger = null;
    pinned = false;
  }

  function showBubble(trigger) {
    if (activeTrigger === trigger) return;
    if (!bubble) {
      bubble = document.createElement('div');
      bubble.className = 'token-bubble';
      // The trigger's accessible name already provides the exact value.
      bubble.setAttribute('aria-hidden', 'true');
      document.body.append(bubble);
    }
    activeTrigger = trigger;
    pinned = false;
    bubble.textContent = trigger.dataset.tokenExact;
    bubble.hidden = false;
    positionBubble();
  }

  function positionBubble() {
    if (!activeTrigger) return;
    const rect = activeTrigger.getBoundingClientRect();
    const {clientWidth, clientHeight} = document.documentElement;
    const offscreen = rect.bottom <= 0 || rect.top >= clientHeight || rect.right <= 0 || rect.left >= clientWidth;
    if (!activeTrigger.isConnected || (offscreen && document.activeElement !== activeTrigger)) {
      hideBubble();
      return;
    }
    const {width, height} = bubble.getBoundingClientRect();
    const left = Math.max(8, Math.min(rect.left + (rect.width - width) / 2, clientWidth - width - 8));
    const preferredTop = rect.top >= height + 14 ? rect.top - height - 6 : rect.bottom + 6;
    const top = Math.max(8, Math.min(preferredTop, clientHeight - height - 8));
    bubble.style.left = `${left}px`;
    bubble.style.top = `${top}px`;
  }

  document.addEventListener('pointerover', event => {
    const trigger = triggerFor(event.target);
    if (trigger && !pinned && event.pointerType !== 'touch') showBubble(trigger);
  });
  document.addEventListener('pointerout', event => {
    if (activeTrigger && triggerFor(event.target) === activeTrigger &&
      triggerFor(event.relatedTarget) !== activeTrigger && !pinned && document.activeElement !== activeTrigger) hideBubble();
  });
  document.addEventListener('focusin', event => {
    const trigger = triggerFor(event.target);
    if (trigger) showBubble(trigger);
  });
  document.addEventListener('focusout', event => {
    if (activeTrigger && event.target === activeTrigger && !pinned) hideBubble();
  });
  document.addEventListener('click', event => {
    const trigger = triggerFor(event.target);
    if (!trigger || (pinned && activeTrigger === trigger)) {
      hideBubble();
      return;
    }
    showBubble(trigger);
    pinned = true;
  });
  document.addEventListener('keydown', event => {
    if (event.key === 'Escape') hideBubble();
  });
  document.addEventListener('scroll', positionBubble, {capture:true, passive:true});
  window.addEventListener('resize', positionBubble);

  window.UsageDisplay = Object.freeze({token, percent, integer, grouped, parseJSON, totals, logHeadings, logCells,
    usageTable, logFilters, logPage, upstreamStatusLabel, exceptionDirection, exceptionDirectionLabel,
    bubbleVisible: () => Boolean(activeTrigger?.isConnected), hideBubble});
})();
