/* 服务状态页：读取 /api/status 并渲染总体状态、各服务 90 天柱状图与状态变化事件。 */
(function () {
  'use strict';

  var STATUS_TEXT = { up: '运行正常', degraded: '响应缓慢', down: '服务异常', unknown: '等待探测' };
  var REFRESH_MS = 30000;

  function $(id) { return document.getElementById(id); }
  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined && text !== null) n.textContent = text;
    return n;
  }
  function pad(n) { return n < 10 ? '0' + n : '' + n; }

  // 统一按北京时间展示，不随浏览器时区变化
  function toBeijing(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return null;
    return new Date(d.getTime() + 8 * 3600 * 1000);
  }
  function fmtClock(iso) {
    if (!iso || iso.indexOf('0001-') === 0) return '—';
    var b = toBeijing(iso);
    if (!b) return '—';
    return pad(b.getUTCHours()) + ':' + pad(b.getUTCMinutes()) + ':' + pad(b.getUTCSeconds());
  }
  function fmtDateTime(iso) {
    if (!iso || iso.indexOf('0001-') === 0) return '—';
    var b = toBeijing(iso);
    if (!b) return '—';
    return pad(b.getUTCMonth() + 1) + '-' + pad(b.getUTCDate()) + ' ' +
      pad(b.getUTCHours()) + ':' + pad(b.getUTCMinutes());
  }
  function dateToUtc(s) {
    var p = String(s).split('-');
    return Date.UTC(Number(p[0]), Number(p[1]) - 1, Number(p[2]));
  }
  function utcToDate(ms) {
    var d = new Date(ms);
    return d.getUTCFullYear() + '-' + pad(d.getUTCMonth() + 1) + '-' + pad(d.getUTCDate());
  }

  var themeBtn = $('theme-toggle');
  if (themeBtn && window.nanmoTheme) {
    themeBtn.innerHTML = window.nanmoTheme.icon();
    themeBtn.addEventListener('click', function () {
      window.nanmoTheme.toggle();
      themeBtn.innerHTML = window.nanmoTheme.icon();
    });
  }

  function renderHead(data) {
    var sub = $('head-sub');
    var updated = data.updated_at ? fmtDateTime(data.updated_at) : '—';
    sub.textContent = '每 ' + data.interval_seconds + ' 秒自动探测一次，记录保留 ' +
      data.retention_days + ' 天。最近更新 ' + updated + '（北京时间）';
  }

  function renderOverall(data) {
    var box = $('overall');
    box.textContent = '';
    var state = data.overall || 'unknown';
    box.dataset.state = state;

    var count = data.counts || {};
    var total = (data.targets || []).length;
    var title = '等待首次探测结果';
    var note = '';
    if (state === 'up') {
      title = '所有服务运行正常';
      note = '最近一次探测中，' + total + ' 项服务全部通过';
    } else if (state === 'degraded') {
      title = '部分服务响应缓慢';
      note = (count.degraded || 0) + ' 项响应时间超过 ' + data.slow_ms + ' 毫秒阈值';
    } else if (state === 'down') {
      title = '部分服务出现异常';
      var names = (data.targets || []).filter(function (t) {
        return t.status === 'down';
      }).map(function (t) { return t.name; });
      note = names.join('、') + ' 未通过最近一次探测';
    }
    box.appendChild(el('span', 'dot'));
    var text = el('div', 'overall-text');
    text.appendChild(el('p', 'overall-title', title));
    if (note) text.appendChild(el('p', 'overall-note', note));
    box.appendChild(text);
  }

  function buildBars(target, retention, today) {
    var bars = el('div', 'bars');
    bars.setAttribute('role', 'img');
    bars.setAttribute('aria-label', target.name + ' 近 ' + retention + ' 天可用率');

    var byDate = {};
    (target.days || []).forEach(function (d) { byDate[d.date] = d; });
    var todayUtc = dateToUtc(today);

    for (var i = retention - 1; i >= 0; i--) {
      var date = utcToDate(todayUtc - i * 86400000);
      var d = byDate[date];
      var bar = el('span', 'bar');
      if (!d || !d.total) {
        bar.className = 'bar none';
        bar.title = date + ' 无数据';
      } else {
        var ratio = d.up / d.total;
        var cls = ratio >= 0.999 ? 'up' : (ratio <= 0.0001 ? 'down' : 'partial');
        var avg = Math.round((d.ms_sum || 0) / d.total);
        bar.className = 'bar ' + cls;
        bar.title = date + ' 可用率 ' + (ratio * 100).toFixed(1) + '%，平均 ' +
          avg + ' 毫秒（' + d.total + ' 次探测）';
      }
      bars.appendChild(bar);
    }
    return bars;
  }

  function renderTargets(data) {
    var wrap = $('targets');
    wrap.textContent = '';
    var retention = data.retention_days || 90;
    var today = data.today;

    (data.targets || []).forEach(function (t) {
      var card = el('article', 'target');
      var top = el('div', 'target-top');
      var head = el('div', 't-head');

      var name = el('h3', 't-name');
      var link = el('a', null, t.name);
      link.href = t.url;
      link.target = '_blank';
      link.rel = 'noopener';
      name.appendChild(link);
      head.appendChild(name);
      if (t.desc) head.appendChild(el('p', 't-desc', t.desc));
      top.appendChild(head);

      var side = el('div', 't-side');
      var pill = el('span', 'pill ' + t.status, STATUS_TEXT[t.status] || t.status);
      side.appendChild(pill);
      top.appendChild(side);
      card.appendChild(top);

      var meta = el('p', 't-meta');
      function addMeta(label, value) {
        if (meta.childNodes.length) meta.appendChild(el('span', 'dotsep', '·'));
        meta.appendChild(document.createTextNode(label));
        meta.appendChild(el('b', null, value));
      }
      if (t.uptime_30d !== null && t.uptime_30d !== undefined) {
        addMeta('近 30 天可用率 ', Number(t.uptime_30d).toFixed(2) + '%');
      }
      if (t.avg_ms_30d !== null && t.avg_ms_30d !== undefined) {
        addMeta('平均响应 ', t.avg_ms_30d > 0 ? t.avg_ms_30d + ' 毫秒' : '不足 1 毫秒');
      }
      if (t.checked_at && t.checked_at.indexOf('0001-') !== 0) {
        addMeta('最近探测 ', fmtClock(t.checked_at));
      }
      if (meta.childNodes.length) card.appendChild(meta);

      if (t.status === 'down' && t.error) {
        card.appendChild(el('p', 't-error', '最近错误：' + t.error));
      }

      card.appendChild(buildBars(t, retention, today));

      var scale = el('div', 'bars-scale');
      scale.appendChild(el('span', null, retention + ' 天前'));
      scale.appendChild(el('span', null, '今天'));
      card.appendChild(scale);

      wrap.appendChild(card);
    });
  }

  function renderEvents(data) {
    var list = $('events');
    list.textContent = '';
    var events = data.events || [];
    if (!events.length) {
      list.appendChild(el('li', 'events-empty', '近期没有状态变化。'));
      return;
    }
    events.slice(0, 20).forEach(function (ev) {
      var li = el('li');
      li.appendChild(el('span', 'ev-time', fmtDateTime(ev.time)));
      var body = el('span', 'ev-body');
      body.appendChild(el('b', null, ev.name));

      var text = '恢复正常';
      var cls = 'ok';
      if (ev.to === 'degraded') { text = '响应缓慢'; cls = 'warn'; }
      if (ev.to === 'down') { text = '服务异常'; cls = 'bad'; }
      body.appendChild(document.createTextNode(' '));
      body.appendChild(el('span', 'ev-tag ' + cls, text));
      if (ev.detail) {
        body.appendChild(document.createTextNode(' '));
        body.appendChild(el('span', 'ev-detail', ev.detail));
      }
      li.appendChild(body);
      list.appendChild(li);
    });
  }

  function render(data) {
    renderHead(data);
    renderOverall(data);
    renderTargets(data);
    renderEvents(data);
  }

  var timer = null;
  function schedule() {
    clearTimeout(timer);
    timer = setTimeout(load, REFRESH_MS);
  }
  function load() {
    fetch('/api/status', { cache: 'no-store' })
      .then(function (res) {
        if (!res.ok) throw new Error('HTTP ' + res.status);
        return res.json();
      })
      .then(render)
      .catch(function () {
        var sub = $('head-sub');
        if (sub) sub.textContent = '读取状态数据失败，稍后自动重试。';
      })
      .then(schedule);
  }

  document.addEventListener('visibilitychange', function () {
    if (!document.hidden) load();
  });

  load();
})();
