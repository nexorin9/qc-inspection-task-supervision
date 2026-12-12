/* ============================================================================
 * 质控检查任务督办系统 · 主屏脚本（接本机只读 JSON 接口）
 *
 * 数据来源：GET /api/snapshot（只读快照）、POST /api/confirm（人工确认闸）、
 *          GET /api/export（导出 xlsx）。离线时回落到本地缓存 demo-snapshot.json。
 *
 * 纪律：图标用 Lucide 内联 SVG（禁 emoji）；状态带文字，不靠颜色单独表意；
 *       三态（加载 / 空 / 错）都是真实 UI 状态，不是装饰。
 *
 * 演示开关（仅用于状态截图，业务数据仍来自接口）：
 *   ?demo=full     默认，拉取接口数据
 *   ?demo=empty    强制空态
 *   ?demo=error    强制错态（QC_401）
 *   ?demo=skeleton 停在骨架屏
 *   ?demo=loading  停在 >2s 的进度条
 *   ?demo=offline  跳过接口，直接显示本地缓存
 * ========================================================================== */
(function () {
  'use strict';

  var params = new URLSearchParams(window.location.search);
  var DEMO = params.get('demo') || '';

  var state = {
    snap: null,
    cached: null,
    selectedId: null,
    view: 'batch',
    offline: false,
    loading: false,
    confirmBusy: false,
    lastError: null
  };

  var STATE_BADGE = {
    '已逾期': 'badge--overdue',
    '待复核': 'badge--pending',
    '待人工确认': 'badge--pending',
    '已人工确认': 'badge--closed',
    '已关闭': 'badge--closed',
    '已派发': 'badge--neutral',
    '执行中': 'badge--neutral',
    '已撤回': 'badge--neutral',
    '已下发': 'badge--neutral'
  };

  var ERROR_TEXT = {
    'QC_401': {
      title: '质控系统返回 401，令牌可能已过期',
      desc: '本窗口已切到只读本地缓存，重新授权后自动恢复拉取；已有结论不受影响。',
      action: '重新授权'
    },
    'QC_CONFIRM_400': {
      title: '写回请求格式不正确',
      desc: '请求体未被接口接受，请重试；重复提交不会产生第二份结果。',
      action: '重新提交'
    },
    'QC_EXPORT_500': {
      title: '进度表导出失败',
      desc: '导出服务暂时不可用，请稍后重试；本批数据仍在本地缓存中。',
      action: '重试导出'
    }
  };

  /* -------------------------------------------------------------------------
   * DOM 小工具
   * ---------------------------------------------------------------------- */
  function $(id) { return document.getElementById(id); }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) { node.className = className; }
    if (text !== undefined && text !== null) { node.textContent = text; }
    return node;
  }

  function clear(node) {
    while (node.firstChild) { node.removeChild(node.firstChild); }
  }

  function badge(text, kind) {
    var node = el('span', 'badge ' + (STATE_BADGE[text] || 'badge--neutral'), text);
    if (kind) { node.classList.add(kind); }
    return node;
  }

  function metaRow(label, value) {
    var wrap = el('div');
    wrap.appendChild(el('dt', null, label));
    wrap.appendChild(el('dd', null, value === undefined || value === null || value === '' ? '—' : String(value)));
    return wrap;
  }

  /* -------------------------------------------------------------------------
   * 数据访问
   * ---------------------------------------------------------------------- */
  function tasks() { return state.snap ? state.snap.tasks : []; }

  function findTask(id) {
    var list = tasks();
    for (var i = 0; i < list.length; i++) { if (list[i].task_id === id) { return list[i]; } }
    return null;
  }

  function findFinding(id) {
    if (!state.snap) { return null; }
    for (var i = 0; i < state.snap.findings.length; i++) {
      if (state.snap.findings[i].finding_id === id) { return state.snap.findings[i]; }
    }
    return null;
  }

  function findingsForTask(task) {
    if (!task) { return []; }
    return (task.finding_ids || []).map(findFinding).filter(Boolean);
  }

  /* -------------------------------------------------------------------------
   * 主表 / 审计链 / 催办草稿
   * ---------------------------------------------------------------------- */
  function renderTasks(list) {
    var tbody = $('task-rows');
    clear(tbody);

    list.forEach(function (task) {
      var tr = el('tr');
      tr.setAttribute('tabindex', '0');
      tr.setAttribute('data-id', task.task_id);
      if (task.task_id === state.selectedId) { tr.classList.add('is-selected'); }

      var tdId = el('td', 'cell-task', task.task_id);
      tdId.setAttribute('data-label', '检查单号');
      tr.appendChild(tdId);

      var tdDept = el('td', null, task.dept_name);
      tdDept.setAttribute('data-label', '责任科室');
      tr.appendChild(tdDept);

      var refs = (task.clause_refs || []).join(' / ');
      var tdClause = el('td', 'cell-clause col-clause');
      tdClause.setAttribute('data-label', '制度条款出处');
      var title = refs + (task.basis_issue ? '（' + task.basis_issue + '）' : '');
      tdClause.setAttribute('title', title);
      tdClause.appendChild(document.createTextNode(refs || '—'));
      if ((task.clause_refs || []).some(function (ref) {
        return !state.snap.clauses || !state.snap.clauses[ref];
      })) {
        tdClause.appendChild(el('span', 'tag-unregistered', ' · 未登记'));
      }
      tr.appendChild(tdClause);

      var tdState = el('td', 'cell-state');
      tdState.setAttribute('data-label', '当前状态');
      tdState.appendChild(badge(task.state));
      tr.appendChild(tdState);

      // 唯一放大的数字：16px 只用在「超期天数」这一列（--text-lg 令牌）。
      var tdOverdue = el('td', 'col-overdue num');
      tdOverdue.setAttribute('data-label', '超期天数');
      if (task.overdue_days > 0) {
        tdOverdue.appendChild(el('span', 'overdue-days', String(task.overdue_days)));
      } else {
        tdOverdue.appendChild(el('span', 'overdue-none', '—'));
      }
      tr.appendChild(tdOverdue);

      var tdNext = el('td', 'cell-next', task.next);
      tdNext.setAttribute('data-label', '下一步该谁动');
      tr.appendChild(tdNext);

      tbody.appendChild(tr);
    });

    $('table-meta').textContent = metaText(list);
  }

  function metaText(list) {
    var overdue = list.filter(function (t) { return t.overdue_days > 0; }).length;
    var waiting = list.filter(function (t) { return (t.next || '').indexOf('责任科室') >= 0; }).length;
    return '共 ' + list.length + ' 张 · 已逾期 ' + overdue + ' 张 · 待科室回报 ' + waiting + ' 张';
  }

  function renderAudit(list) {
    var tbody = $('audit-rows');
    clear(tbody);
    list.forEach(function (row) {
      var tr = el('tr');
      [['time', '发生时间', 'cell-task'], ['actor', '操作人', ''], ['action', '动作', ''],
       ['from', '前状态', ''], ['to', '后状态', ''], ['detail', '详情', 'cell-clause']]
        .forEach(function (col) {
          var td = el('td', col[2], row[col[0]] || '—');
          td.setAttribute('data-label', col[1]);
          if (col[0] === 'detail') { td.setAttribute('title', row[col[0]] || ''); }
          tr.appendChild(td);
        });
      tbody.appendChild(tr);
    });
  }

  function renderUrges(list) {
    var host = $('urge-list');
    clear(host);
    if (!list || list.length === 0) {
      host.appendChild(el('p', 'placeholder__desc', '本批没有超期项，暂无催办话术草稿。'));
      return;
    }
    list.forEach(function (draft) {
      var card = el('article', 'urgecard');
      var body = el('div');
      var head = el('div', 'urgecard__head');
      head.appendChild(el('strong', null, draft.dept_name));
      head.appendChild(badge('超期 ' + draft.max_overdue_days + ' 天', 'badge--overdue'));
      body.appendChild(head);
      body.appendChild(el('p', 'urgecard__meta',
        '批次 ' + draft.batch_no + ' · ' + (draft.task_ids || []).length + ' 张 · 单号 ' +
        (draft.task_ids || []).join('、')));
      body.appendChild(el('p', 'urgecard__text', draft.text));
      card.appendChild(body);

      var copy = el('button', 'btn btn--ghost urgecard__copy', '复制话术');
      copy.type = 'button';
      copy.addEventListener('click', function () { copyText(draft.text); });
      card.appendChild(copy);
      host.appendChild(card);
    });
  }

  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () { toast('催办话术已复制'); },
        function () { toast('复制失败，请手动选择文本'); });
      return;
    }
    toast('当前环境不支持剪贴板，请手动选择文本');
  }

  /* -------------------------------------------------------------------------
   * 证据抽屉：clause_ref / 条款原文 / 证据行号 / model_meta / 确认人与时间
   * ---------------------------------------------------------------------- */
  function clauseOf(ref) {
    return state.snap && state.snap.clauses ? state.snap.clauses[ref] : null;
  }

  function renderDrawer(task) {
    if (!task) { return; }
    $('drawer-eyebrow').textContent = '检查单 ' + task.task_id;
    $('drawer-title').textContent = task.dept_name;

    var stateBadge = $('drawer-state');
    stateBadge.className = 'badge ' + (STATE_BADGE[task.state] || 'badge--neutral');
    stateBadge.textContent = task.state;
    if (task.overdue_days > 0) {
      stateBadge.className = 'badge badge--overdue';
      stateBadge.textContent = '已逾期 ' + task.overdue_days + ' 天';
    }
    $('drawer-mode').textContent = '口径 ' + (state.snap ? state.snap.catalog_version : 'CS2021.1');

    // 条款出处 + 条款原文
    var list = $('drawer-clauses');
    clear(list);
    (task.clause_refs || []).forEach(function (ref) {
      var clause = clauseOf(ref);
      var item = el('li', 'clauseitem');
      item.appendChild(el('p', 'clauseitem__ref', ref));
      if (clause && clause.text) {
        item.appendChild(el('p', 'clauseitem__basis', clause.system + ' · ' + clause.level + ' · ' + clause.basis));
        item.appendChild(el('p', 'clauseitem__text', clause.text));
      } else {
        item.appendChild(el('p', 'clauseitem__basis', '该依据未登记或条款原文为空，不进入人工确认清单'));
        item.appendChild(el('p', 'clauseitem__text', '按制度要求，检查单须挂接可查条款依据后才能出结论。'));
      }
      list.appendChild(item);
    });

    // 结论（含证据抽屉全部字段）
    var host = $('drawer-finding');
    clear(host);
    var findings = findingsForTask(task);
    if (findings.length === 0) {
      renderFindingPlaceholder(host, task);
    } else {
      findings.forEach(function (f) { host.appendChild(renderFinding(f, task)); });
    }

    // 时间轴（由接口字段组装，不写死演示数据）
    var timeline = $('drawer-timeline');
    clear(timeline);
    var events = [];
    if (task.issued_at) { events.push({ title: '质控科 督查专员 派发检查单', time: task.issued_at, sub: '已下发 → 已派发' }); }
    if (task.overdue_days > 0) { events.push({ title: '到达截止时间未闭环', time: task.deadline, sub: '派生：已逾期 ' + task.overdue_days + ' 天' }); }
    findings.forEach(function (f) {
      events.push({ title: f.defect_type, time: f.occurred_at || '', sub: '结论待人工确认 · ' + f.clause_ref });
    });
    if (events.length === 0) { events.push({ title: '本单尚未有事件', time: task.deadline || '', sub: '等待责任科室回报' }); }
    events.forEach(function (item, index) {
      var li = el('li', 'timeline__item' + (index === events.length - 1 ? ' timeline__item--last' : ''));
      li.appendChild(el('span', 'timeline__dot'));
      var body = el('div');
      body.appendChild(el('p', 'timeline__title', item.title));
      body.appendChild(el('p', 'timeline__time', (item.time || '—') + ' · ' + item.sub));
      li.appendChild(body);
      timeline.appendChild(li);
    });

    resetConfirmPanel();
    updateConfirmButton();
  }

  function renderFinding(f, task) {
    var box = el('div', 'finding');
    var head = el('div', 'finding__head');
    head.appendChild(el('p', 'finding__type', f.defect_type || '待人工确认的结论'));
    head.appendChild(badge(f.review_status || '待人工确认'));
    box.appendChild(head);
    box.appendChild(el('p', 'finding__quote', f.quote || ''));

    var meta = el('dl', 'finding__meta');
    meta.appendChild(metaRow('clause_ref', f.clause_ref));
    meta.appendChild(metaRow('条款原文', f.clause_text));
    meta.appendChild(metaRow('证据行号', (f.evidence_refs || []).join(' / ')));
    meta.appendChild(metaRow('回报来源', f.source_file ? f.source_file + ':行' + f.source_line : '—'));
    var mm = f.model_meta || {};
    meta.appendChild(metaRow('model_meta', [mm.model, mm.prompt_hash, mm.schema_hash, mm.result_status]
      .filter(Boolean).join(' · ')));
    meta.appendChild(metaRow('确认人', f.confirmed_by || '未确认'));
    meta.appendChild(metaRow('确认时间', f.confirmed_at || '未确认'));
    meta.appendChild(metaRow('回执号', f.receipt_id || '未生成'));
    meta.appendChild(metaRow('回报人', f.reporter));
    meta.appendChild(metaRow('回报时间', f.occurred_at));
    meta.appendChild(metaRow('取证方式', task.evidence_mode));
    meta.appendChild(metaRow('超期天数', f.overdue_days > 0 ? f.overdue_days : '—'));
    box.appendChild(meta);
    return box;
  }

  function renderFindingPlaceholder(host, task) {
    var head = el('div', 'finding__head');
    var isIssue = !!task.basis_issue;
    head.appendChild(el('p', 'finding__type', isIssue ? '依据校验不通过' : '还没有收到科室回报'));
    head.appendChild(badge(isIssue ? '不进清单' : '待回报'));
    host.appendChild(head);
    host.appendChild(el('p', 'finding__quote', isIssue ? task.basis_issue : '本单尚未收到回报，暂无待人工确认的结论。'));
    var meta = el('dl', 'finding__meta');
    meta.appendChild(metaRow('取证方式', task.evidence_mode));
    meta.appendChild(metaRow('截止时间', task.deadline));
    meta.appendChild(metaRow('下一步该谁动', task.next));
    host.appendChild(meta);
  }

  /* -------------------------------------------------------------------------
   * 加载 / 空 / 错三态
   * ---------------------------------------------------------------------- */
  function showSkeleton() {
    state.loading = true;
    $('task-skeleton').hidden = false;
    $('task-table').hidden = true;
    $('task-empty').hidden = true;
    $('task-error').hidden = true;
    $('load-progress').hidden = true;
    $('btn-pull').disabled = true;
    $('btn-pull').setAttribute('aria-busy', 'true');
    $('btn-pull-text').textContent = '拉取中…';
  }

  function showProgress() {
    if (!state.loading) { return; }
    $('load-progress').hidden = false;
    $('load-progress-bar').style.setProperty('--progress-pct', '35%');
  }

  function hideLoading() {
    state.loading = false;
    $('task-skeleton').hidden = true;
    $('task-table').hidden = false;
    $('load-progress').hidden = true;
    $('btn-pull').disabled = false;
    $('btn-pull').removeAttribute('aria-busy');
    $('btn-pull-text').textContent = '拉取本批检查单';
  }

  function clearDrawer() {
    state.selectedId = null;
    $('drawer-eyebrow').textContent = '检查单 —';
    $('drawer-title').textContent = '未选择检查单';
    clear($('drawer-clauses'));
    clear($('drawer-finding'));
    clear($('drawer-timeline'));
    resetConfirmPanel();
    closeDrawer();
  }

  function showEmpty() {
    state.loading = false;
    clearDrawer();
    $('task-skeleton').hidden = true;
    $('task-table').hidden = true;
    $('task-error').hidden = true;
    $('task-empty').hidden = false;
    $('load-progress').hidden = true;
    $('btn-pull').disabled = false;
    $('btn-pull-text').textContent = '拉取本批检查单';
  }

  function showError(code, message) {
    state.loading = false;
    clearDrawer();
    var counts = document.querySelectorAll('.nav__count');
    for (var i = 0; i < counts.length; i++) { counts[i].textContent = '—'; }
    var info = ERROR_TEXT[code] || {
      title: '本批检查单暂时无法加载',
      desc: message || '请稍后重试，或点「查看本地缓存」使用已落盘的结论。',
      action: '重试拉取'
    };
    $('error-title').textContent = info.title;
    $('error-desc').textContent = info.desc;
    $('error-code').textContent = '错误码 ' + code + ' · 请求 ' + new Date().toLocaleString('zh-CN');
    $('error-retry').textContent = info.action;
    $('task-skeleton').hidden = true;
    $('task-table').hidden = true;
    $('task-empty').hidden = true;
    $('task-error').hidden = false;
    $('load-progress').hidden = true;
    $('btn-pull').disabled = false;
    $('btn-pull-text').textContent = '拉取本批检查单';
  }

  function setOffline(on) {
    state.offline = on;
    $('offline-banner').hidden = !on;
    $('conn-dot').className = 'statusdot ' + (on ? 'statusdot--offline' : 'statusdot--ok');
    $('conn-label').textContent = on ? '离线 · 显示本地缓存' : '已连接院内质控系统';
  }

  /* -------------------------------------------------------------------------
   * 拉取：接口优先，失败回落本地缓存
   * ---------------------------------------------------------------------- */
  function loadSnapshot() {
    if (DEMO === 'loading' || DEMO === 'skeleton') { clearDrawer(); }
    if (DEMO === 'error') { showError('QC_401'); return; }
    if (DEMO === 'skeleton') { showSkeleton(); return; }
    if (DEMO === 'loading') { showSkeleton(); window.setTimeout(showProgress, 0); return; }

    showSkeleton();
    var progressTimer = window.setTimeout(showProgress, 2000);

    if (DEMO === 'offline') {
      window.clearTimeout(progressTimer);
      loadFromCache(true);
      return;
    }

    fetch('/api/snapshot', { cache: 'no-store' })
      .then(function (resp) {
        if (!resp.ok) {
          return resp.json().catch(function () { return {}; }).then(function (body) {
            var err = new Error('接口状态 ' + resp.status);
            err.code = body.error_code || ('QC_' + resp.status);
            throw err;
          });
        }
        return resp.json();
      })
      .then(function (snap) {
        window.clearTimeout(progressTimer);
        state.cached = snap;
        setOffline(false);
        applySnapshot(DEMO === 'empty' ? emptyCopy(snap) : snap);
        hideLoading();
        if (DEMO === 'empty') { showEmpty(); }
      })
      .catch(function (err) {
        window.clearTimeout(progressTimer);
        loadFromCache(false, err.code || 'QC_NETWORK', err.message);
      });
  }

  function emptyCopy(snap) {
    var copy = JSON.parse(JSON.stringify(snap));
    copy.tasks = [];
    copy.findings = [];
    copy.audits = [];
    copy.urge_drafts = [];
    return copy;
  }

  function loadFromCache(force, code, message) {
    var use = state.cached;
    if (use) {
      setOffline(true);
      applySnapshot(use);
      hideLoading();
      toast('接口不可用，已切到本地缓存');
      return;
    }
    fetch('/demo-snapshot.json', { cache: 'no-store' })
      .then(function (resp) {
        if (!resp.ok) { throw new Error('缓存状态 ' + resp.status); }
        return resp.json();
      })
      .then(function (snap) {
        state.cached = snap;
        setOffline(true);
        applySnapshot(snap);
        hideLoading();
        toast('接口不可用，已切到本地缓存');
      })
      .catch(function () { showError(code || 'QC_NETWORK', message); });
  }

  function applySnapshot(snap) {
    state.snap = snap;
    $('page-eyebrow').textContent = '批次 ' + snap.batch_no + ' · 口径版本 ' + snap.catalog_version;
    $('last-scan').textContent = '上次扫描 ' + snap.generated_at.replace('T', ' ').slice(0, 16);
    var counts = document.querySelectorAll('.nav__count');
    if (counts.length >= 4) {
      counts[0].textContent = String(snap.tasks.length);
      counts[1].textContent = String(snap.tasks.filter(function (t) { return t.overdue_days > 0; }).length);
      counts[2].textContent = String(snap.tasks.filter(function (t) {
        return (t.next || '').indexOf('责任科室') >= 0;
      }).length);
      counts[3].textContent = String(snap.audits.length);
    }
    renderUrges(snap.urge_drafts || []);
    setView(state.view);
    var pick = snap.tasks.filter(function (t) {
      return t.finding_ids && t.finding_ids.length > 0 && t.overdue_days > 0;
    })[0] || snap.tasks.filter(function (t) { return t.finding_ids && t.finding_ids.length > 0; })[0];
    if (pick) {
      selectTask(pick.task_id, true);
    } else {
      clearDrawer();
    }
  }

  /* -------------------------------------------------------------------------
   * 视图 / 选中 / 抽屉
   * ---------------------------------------------------------------------- */
  var VIEWS = {
    batch: {
      title: '本批还欠着的检查单',
      tableTitle: '本批检查单',
      desc: '主屏只放一个主角：本批还欠着的检查单。粘性表头、行悬停可用；超期天数 16px 只在这一列放大。点任意一行看条款出处与证据行号。',
      filter: function () { return tasks(); }
    },
    due: {
      title: '到期与超期',
      tableTitle: '已逾期检查单',
      desc: '超期是派生事实：判定时点晚于截止时间就算超期，不靠人工记。下方列出本批已逾期的检查单。',
      filter: function () { return tasks().filter(function (t) { return t.overdue_days > 0; }); }
    },
    urge: {
      title: '催办清单',
      tableTitle: '待责任科室回报',
      desc: '下一步该谁动由状态机推导；催办话术草稿按科室与批次聚合，可直接复制下发。',
      filter: function () { return tasks().filter(function (t) { return (t.next || '').indexOf('责任科室') >= 0; }); }
    },
    audit: {
      title: '审计链',
      tableTitle: '审计链',
      desc: '状态只经事件推进，每一步都留下人员、时间、内容与前后状态；审计条目只增不改。',
      filter: null
    }
  };

  function setView(name) {
    var view = VIEWS[name];
    if (!view) { return; }
    state.view = name;

    var items = document.querySelectorAll('.nav__item');
    for (var i = 0; i < items.length; i++) {
      var active = items[i].getAttribute('data-view') === name;
      items[i].classList.toggle('is-active', active);
      if (active) { items[i].setAttribute('aria-current', 'page'); }
      else { items[i].removeAttribute('aria-current'); }
    }

    $('view-title').textContent = view.title;
    $('view-desc').textContent = view.desc;
    $('urge-card').hidden = name !== 'urge';

    if (name === 'audit') {
      $('view-tasks').hidden = true;
      $('view-audit').hidden = false;
      renderAudit(state.snap ? state.snap.audits : []);
    } else {
      $('view-tasks').hidden = false;
      $('view-audit').hidden = true;
      $('table-title').textContent = view.tableTitle;
      renderTasks(view.filter());
    }
  }

  function selectTask(id, quiet) {
    var task = findTask(id);
    if (!task) { return; }
    state.selectedId = id;

    var rows = $('task-rows').querySelectorAll('tr');
    for (var i = 0; i < rows.length; i++) {
      rows[i].classList.toggle('is-selected', rows[i].getAttribute('data-id') === id);
    }

    renderDrawer(task);
    if (!quiet) { openDrawer(); }
  }

  function openDrawer() {
    var drawer = $('drawer');
    drawer.classList.remove('is-hidden');
    drawer.setAttribute('aria-hidden', 'false');
    void drawer.offsetWidth;
    drawer.classList.remove('is-closed');
  }

  function closeDrawer() {
    var drawer = $('drawer');
    drawer.classList.add('is-closed');
    drawer.setAttribute('aria-hidden', 'true');
    window.setTimeout(function () { drawer.classList.add('is-hidden'); }, 240);
  }

  /* -------------------------------------------------------------------------
   * 人工确认闸：勾选 + 工号后才允许提交；进行中禁用，成功回执，失败重试
   * ---------------------------------------------------------------------- */
  function currentPendingIds() {
    var task = findTask(state.selectedId);
    return findingsForTask(task).filter(function (f) {
      return (f.review_status || '待人工确认') === '待人工确认';
    }).map(function (f) { return f.finding_id; });
  }

  function idempotencyKey(ids, operator) {
    return ids.slice().sort().join(',') + '|' + operator;
  }

  function updateConfirmButton() {
    var checked = $('confirm-check').checked;
    var operator = $('confirm-operator').value.trim();
    var pending = currentPendingIds().length;
    $('btn-confirm').disabled = !checked || !operator || pending === 0 || state.confirmBusy;
    $('confirm-hint').textContent = !checked
      ? '结论一律「待人工确认」；未勾选确认时按钮禁用，不会发出写回请求。'
      : (!operator ? '请填写确认人工号，写回后回执将绑定该工号。'
        : (pending === 0 ? '本单没有待确认的结论。' : '已勾选 ' + pending + ' 条结论，提交后将一次幂等写回。'));
  }

  function resetConfirmPanel() {
    $('confirm-check').checked = false;
    $('confirm-operator').value = '';
    $('confirm-result').hidden = true;
    $('confirm-result').className = 'confirm-result';
    $('btn-retry').hidden = true;
    $('btn-confirm').disabled = true;
    $('btn-confirm').textContent = '确认并写回';
  }

  function submitConfirm() {
    // 前端闸门：未勾选 / 未填工号一律不发请求；服务端另有同规格闸门。
    if (!$('confirm-check').checked || !$('confirm-operator').value.trim()) {
      updateConfirmButton();
      return;
    }
    var ids = currentPendingIds();
    if (ids.length === 0) { return; }

    var operator = $('confirm-operator').value.trim();
    var body = {
      finding_ids: ids,
      confirmed: true,
      confirmed_by: operator,
      idempotency_key: idempotencyKey(ids, operator)
    };
    state.confirmBusy = true;
    $('btn-confirm').disabled = true;
    $('btn-retry').disabled = true;
    $('btn-confirm').textContent = '写回中…';
    $('confirm-result').hidden = true;

    fetch('/api/confirm', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body)
    })
      .then(function (resp) {
        return resp.json().then(function (data) { return { ok: resp.ok, data: data }; });
      })
      .then(function (out) {
        state.confirmBusy = false;
        $('btn-retry').disabled = false;
        var data = out.data;
        if (!out.ok || data.error_code) {
          showConfirmError(data.error_code || 'QC_CONFIRM_500', data.message || '写回失败');
          return;
        }
        ids.forEach(function (id) {
          var f = findFinding(id);
          if (f) {
            f.review_status = '已人工确认';
            f.confirmed_by = data.confirmed_by || operator;
            f.confirmed_at = data.confirmed_at;
            f.receipt_id = data.receipt_id;
          }
        });
        var result = $('confirm-result');
        result.className = 'confirm-result';
        result.textContent = '写回成功 · 回执号 ' + data.receipt_id +
          (data.duplicate ? '（重复提交，返回原回执）' : '') + ' · 确认人 ' + operator;
        result.hidden = false;
        $('btn-confirm').textContent = data.duplicate ? '已写回' : '确认并写回';
        $('btn-retry').hidden = true;
        toast('回执号 ' + data.receipt_id);
        renderDrawer(findTask(state.selectedId));
        result.hidden = false;
      })
      .catch(function (err) {
        state.confirmBusy = false;
        $('btn-retry').disabled = false;
        showConfirmError('QC_NETWORK', err.message);
      });
  }

  function showConfirmError(code, message) {
    var result = $('confirm-result');
    result.className = 'confirm-result is-error';
    result.textContent = '写回失败 · 错误码 ' + code + ' · ' + message;
    result.hidden = false;
    $('btn-confirm').textContent = '确认并写回';
    $('btn-retry').hidden = false;
    updateConfirmButton();
  }

  /* -------------------------------------------------------------------------
   * 破坏性操作二次确认（撤回 / 批量确认 / 清空缓存）
   * ---------------------------------------------------------------------- */
  var dialogTrigger = null;
  var dialogAction = null;

  function askDestructive(op, scope, onConfirm) {
    var dialog = $('confirm-dialog');
    dialogTrigger = document.activeElement;
    dialogAction = onConfirm;
    $('confirm-dialog-title').textContent = '确认执行：' + op;
    $('confirm-dialog-desc').textContent = '此操作影响范围：' + scope + '。请核对后再执行，操作将记入审计链。';
    $('confirm-dialog-scope').textContent = scope;
    if (typeof dialog.showModal === 'function') { dialog.showModal(); }
    else { dialog.setAttribute('open', ''); }
    $('confirm-dialog-cancel').focus();
  }

  function closeDialog() {
    var dialog = $('confirm-dialog');
    if (typeof dialog.close === 'function') { dialog.close(); }
    else { dialog.removeAttribute('open'); }
    if (dialogTrigger && dialogTrigger.focus) { dialogTrigger.focus(); }
    dialogTrigger = null;
    dialogAction = null;
  }

  function bindDestructive() {
    $('btn-withdraw').addEventListener('click', function () {
      askDestructive('撤回检查单', '检查单 ' + (state.selectedId || '未选中') + ' 将被退回已撤回状态', function () {
        toast('已记录撤回确认：' + state.selectedId + '（执行由内核处理）');
      });
    });
    $('btn-batch-confirm').addEventListener('click', function () {
      var count = tasks().reduce(function (n, t) { return n + findingsForTask(t).length; }, 0);
      askDestructive('批量确认写回', '本批 ' + tasks().length + ' 张单的 ' + count + ' 条待确认结论', function () {
        toast('已记录批量确认确认：' + count + ' 条结论');
      });
    });
    $('btn-clear-cache').addEventListener('click', function () {
      askDestructive('清空本批缓存', '批次 ' + (state.snap ? state.snap.batch_no : '—') + ' 的本地缓存与未写回结论', function () {
        state.cached = null;
        toast('已记录清空缓存确认');
      });
    });
    $('confirm-dialog-cancel').addEventListener('click', closeDialog);
    $('confirm-dialog-ok').addEventListener('click', function () {
      var action = dialogAction;
      closeDialog();
      if (action) { action(); }
    });
    $('confirm-dialog').addEventListener('cancel', function (event) {
      event.preventDefault();
      closeDialog();
    });
  }

  /* -------------------------------------------------------------------------
   * 轻提示与事件绑定
   * ---------------------------------------------------------------------- */
  var toastTimer = null;
  function toast(message) {
    var node = $('toast');
    node.textContent = message;
    node.hidden = false;
    if (toastTimer) { window.clearTimeout(toastTimer); }
    toastTimer = window.setTimeout(function () { node.hidden = true; }, 4000);
  }

  function bind() {
    document.querySelectorAll('.nav__item').forEach(function (item) {
      item.addEventListener('click', function () { setView(item.getAttribute('data-view')); });
    });

    $('task-rows').addEventListener('click', function (event) {
      var row = event.target.closest('tr');
      if (row) { selectTask(row.getAttribute('data-id')); }
    });
    $('task-rows').addEventListener('keydown', function (event) {
      if (event.key !== 'Enter' && event.key !== ' ') { return; }
      var row = event.target.closest('tr');
      if (!row) { return; }
      event.preventDefault();
      selectTask(row.getAttribute('data-id'));
    });

    $('drawer-close').addEventListener('click', closeDrawer);
    $('btn-pull').addEventListener('click', loadSnapshot);
    $('empty-pull').addEventListener('click', loadSnapshot);
    $('error-retry').addEventListener('click', loadSnapshot);
    $('error-cache').addEventListener('click', function () { loadFromCache(true); });
    $('btn-export').addEventListener('click', function () {
      window.location.assign('/api/export');
      toast('正在导出《本批督查进度表》');
    });

    $('confirm-check').addEventListener('change', updateConfirmButton);
    $('confirm-operator').addEventListener('input', updateConfirmButton);
    $('btn-confirm').addEventListener('click', submitConfirm);
    $('btn-retry').addEventListener('click', submitConfirm);
    bindDestructive();
  }

  function start() {
    if (!$('task-rows')) { return; }
    bind();
    loadSnapshot();

    if (window.matchMedia('(max-width: 1439px)').matches) {
      var drawer = $('drawer');
      drawer.classList.add('is-closed');
      drawer.classList.add('is-hidden');
      drawer.setAttribute('aria-hidden', 'true');
    }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', start);
  } else {
    start();
  }
})();
