/* Network quality dashboard extension. */
(() => {
  const originalDashboard = window.viewDashboard;
  const originalSettings = window.viewSettings;
  const colors = ['#e85d3d', '#2e9e6b', '#3569ee', '#e9a13b', '#765fe8', '#4aa8c4'];
  const networkRefreshInterval = 2 * 60 * 1000;
  const hiddenTargets = new Set();
  const timeoutSignal = (ms) => (typeof AbortSignal !== 'undefined' && AbortSignal.timeout ? AbortSignal.timeout(ms) : undefined);
  let pingData = { targets: [], samples: [] };
  let networkLoaded = false;
  let networkLoadPromise = null;
  let networkRetryAt = 0;
  let networkNextRefreshAt = 0;
  let networkFailureCount = 0;
  let networkError = false;
  let networkRetryTimer = 0;

  function displaySeries(targetID, start, end) {
    return pingData.samples
      .filter(sample => sample.targetId === targetID)
      .map(sample => ({
        time: new Date(sample.checkedAt).getTime(),
        value: sample.received > 0 && Number.isFinite(sample.avgMs) ? sample.avgMs : null,
      }))
      .filter(point => Number.isFinite(point.time) && point.time >= start && point.time <= end)
      .sort((a, b) => a.time - b.time);
  }

  // Keep the SVG light on mobile while retaining local min/max points so a
  // short latency spike is not smoothed away by downsampling.
  function compactSeries(points, limit) {
    if (points.length <= limit) return points;
    const result = [];
    const bucketSize = (points.length - 1) / Math.max(1, limit - 1);
    for (let bucket = 0; bucket < limit; bucket += 1) {
      const from = Math.floor(bucket * bucketSize);
      const to = Math.min(points.length, Math.max(from + 1, Math.floor((bucket + 1) * bucketSize)));
      const candidates = points.slice(from, to);
      if (!candidates.length) continue;
      const chosen = [candidates[0], candidates[candidates.length - 1]];
      const valid = candidates.filter(point => point.value !== null);
      if (valid.length) {
        chosen.push(valid.reduce((a, b) => a.value < b.value ? a : b));
        chosen.push(valid.reduce((a, b) => a.value > b.value ? a : b));
      }
      chosen.sort((a, b) => a.time - b.time).forEach(point => {
        const previous = result[result.length - 1];
        if (!previous || previous.time !== point.time || previous.value !== point.value) result.push(point);
      });
    }
    return result;
  }

  function smoothPath(points, x, y) {
    if (!points.length) return '';
    const pts = points.map(point => [x(point.time), y(point.value)]);
    if (pts.length < 3) return pts.map((pt, i) => (i ? 'L' : 'M') + pt[0].toFixed(1) + ',' + pt[1].toFixed(1)).join(' ');
    let path = `M${pts[0][0].toFixed(1)},${pts[0][1].toFixed(1)}`;
    for (let i = 0; i < pts.length - 1; i += 1) {
      const p0 = pts[Math.max(0, i - 1)], p1 = pts[i], p2 = pts[i + 1], p3 = pts[Math.min(pts.length - 1, i + 2)];
      const c1x = p1[0] + (p2[0] - p0[0]) / 6, c1y = p1[1] + (p2[1] - p0[1]) / 6;
      const c2x = p2[0] - (p3[0] - p1[0]) / 6, c2y = p2[1] - (p3[1] - p1[1]) / 6;
      path += ` C${c1x.toFixed(1)},${c1y.toFixed(1)} ${c2x.toFixed(1)},${c2y.toFixed(1)} ${p2[0].toFixed(1)},${p2[1].toFixed(1)}`;
    }
    return path;
  }

  function chart() {
    const mobile = window.matchMedia('(max-width: 800px)').matches;
    const width = mobile ? 360 : 900;
    const height = mobile ? 150 : 220;
    const left = mobile ? 34 : 44, right = mobile ? 8 : 14;
    const top = mobile ? 12 : 18, bottom = mobile ? 26 : 34;
    const innerW = width - left - right, innerH = height - top - bottom;
    const now = Date.now(), start = now - 24 * 60 * 60 * 1000;
    const seriesByTarget = pingData.targets.map(target => compactSeries(displaySeries(target.id, start, now), mobile ? 72 : 240));
    const values = seriesByTarget.flatMap((series, index) => hiddenTargets.has(pingData.targets[index].id) ? [] : series
      .filter(point => point.value !== null)
      .map(point => point.value));
    const maximum = Math.max(10, ...(values.length ? values : [100]));
    const yMax = Math.ceil(maximum / 100) * 100;
    const x = time => left + Math.max(0, Math.min(1, (time - start) / (now - start))) * innerW;
    const y = value => top + innerH - (Math.max(0, value) / yMax) * innerH;
    let svg = `<svg class="nq-chart" viewBox="0 0 ${width} ${height}" preserveAspectRatio="none" role="img" aria-label="24小时延迟趋势"><style>text{font-family:Arial,"Noto Sans CJK SC","Microsoft YaHei",sans-serif;font-weight:400;letter-spacing:0;text-rendering:geometricPrecision}</style>`;
    for (let index = 0; index <= 4; index += 1) {
      const yy = top + innerH * index / 4;
      const value = (yMax * (4 - index) / 4).toFixed(0);
      svg += `<line x1="${left}" x2="${width - right}" y1="${yy}" y2="${yy}" stroke="#eee3cd"/><text x="${left - 6}" y="${yy + 4}" text-anchor="end" fill="#756c5e" font-size="11">${value}</text>`;
    }
    [0, .5, 1].forEach(position => {
      const xx = left + innerW * position;
      const date = new Date(start + (now - start) * position);
      svg += `<text x="${xx}" y="${height - 10}" text-anchor="${position === 0 ? 'start' : position === 1 ? 'end' : 'middle'}" fill="#756c5e" font-size="11">${date.getMonth() + 1}/${date.getDate()} ${String(date.getHours()).padStart(2, '0')}:${String(date.getMinutes()).padStart(2, '0')}</text>`;
    });
    pingData.targets.forEach((target, index) => {
      if (hiddenTargets.has(target.id)) return;
      const series = seriesByTarget[index];
      let segment = [];
      const flush = () => {
        if (segment.length) svg += `<path class="curve" d="${smoothPath(segment, x, y)}" fill="none" stroke="${colors[index % colors.length]}" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" opacity="0.92"/>`;
        segment = [];
      };
      series.forEach(point => {
        if (point.value === null) { flush(); return; }
        segment.push(point);
      });
      flush();
    });
    return `${svg}</svg>`;
  }

  function renderNetwork(dashboard) {
    let card = dashboard.querySelector('.network-quality-card');
    if (!card) { card = document.createElement('section'); card.className = 'card section network-quality-card'; dashboard.append(card); }
    const targets = pingData.targets.map((target, index) => {
      const summary = pingData.summary24h?.[target.id];
      const hasSummary = summary && summary.checks > 0;
      const latency = hasSummary ? `${(Number(summary.averageMs)||0).toFixed(1)}ms` : '--';
      const loss = hasSummary ? `${(Number(summary.lossPercent)||0).toFixed(2)}%` : '--';
      const hidden = hiddenTargets.has(target.id);
      return `<button type="button" class="network-quality-target ${hidden ? 'is-hidden' : 'active'}" data-nq-target="${window.esc(target.id)}" title="${window.esc(target.name)}"><i class="nq-dot" style="background:${colors[index % colors.length]}"></i><b class="nq-name">${window.esc(target.name)}</b><span class="nq-val"><strong>${latency}</strong><span class="nq-loss">${loss}</span></span></button>`;
    }).join('');
    card.innerHTML = `<div class="network-quality-head"><h2>网络质量</h2><span class="sub">24 小时</span></div>${pingData.targets.length ? chart() : `<div class="nq-empty">${networkLoaded ? '暂无监测目标' : networkError ? '加载失败，正在重试' : '加载中'}</div>`}<div class="network-quality-targets">${targets}</div>`;
    card.querySelectorAll('[data-nq-target]').forEach(button => button.onclick = () => {
      const id = button.dataset.nqTarget;
      if (hiddenTargets.has(id)) hiddenTargets.delete(id); else hiddenTargets.add(id);
      renderNetwork(dashboard);
    });
  }

  function ensureNetworkHost() {
    const view = document.querySelector('#view');
    if (!view) return null;
    let host = document.querySelector('#network-quality-host');
    if (!host) {
      host = document.createElement('div');
      host.id = 'network-quality-host';
      host.className = 'network-quality-host';
    }
    // The main dashboard is rebuilt by the metrics poller. Reinsert the host
    // as a sibling every time instead of relying on a stale DOM reference.
    if (host.parentNode !== view.parentNode || !(view.compareDocumentPosition(host) & Node.DOCUMENT_POSITION_FOLLOWING)) {
      view.insertAdjacentElement('afterend', host);
    }
    return host;
  }

  // 加载失败后的重试：仪表盘 2 秒刷新不再顺带调 loadNetwork，首次加载
  // 失败后若没人再排重试，卡会一直空着。这里按已有 backoff 用
  // setTimeout 排一次重试，只在仍停留在仪表盘页时执行；成功路径上
  // 不设任何定时器。
  function scheduleNetworkRetry() {
    if (networkRetryTimer) clearTimeout(networkRetryTimer);
    networkRetryTimer = 0;
    const delay = networkRetryAt - Date.now();
    if (delay <= 0) return;
    networkRetryTimer = setTimeout(() => {
      networkRetryTimer = 0;
      if (document.querySelector('#view .dashboard-grid')) loadNetwork();
    }, delay);
  }

  async function loadNetwork() {
    if (networkLoadPromise) return networkLoadPromise;
    if (Date.now() < networkRetryAt) { scheduleNetworkRetry(); return; }
    if (Date.now() < networkNextRefreshAt) return;
    networkLoadPromise = (async () => {
      const controller = new AbortController();
      const timeout = setTimeout(() => controller.abort(), 8000);
      try {
        const response = await fetch('/api/network-quality', { credentials: 'same-origin', cache: 'no-store', signal: controller.signal });
        if (!response.ok) { const error = new Error(`network-quality: ${response.status}`); error.status = response.status; throw error; }
        pingData = await response.json();
        networkLoaded = true;
        if (!pingData.targets) pingData.targets = [];
        if (!pingData.samples) pingData.samples = [];
        if (!pingData.summary24h) pingData.summary24h = {};
        networkFailureCount = 0;
        networkError = false;
        networkRetryAt = 0;
        if (networkRetryTimer) { clearTimeout(networkRetryTimer); networkRetryTimer = 0; }
        networkNextRefreshAt = Date.now() + networkRefreshInterval;
        if (document.querySelector('#view .dashboard-grid')) {
          const host = ensureNetworkHost();
          if (host) renderNetwork(host);
        }
      } catch (error) {
        if (error?.status === 401) { networkNextRefreshAt = 0; return; }
        // A direct route can temporarily stall while a proxy route works.
        // Retry with backoff via a timer: nothing else polls anymore, so
        // the failed load has to schedule its own next attempt.
        networkFailureCount += 1;
        networkError = true;
        if (document.querySelector('#view .dashboard-grid')) {
          const host = ensureNetworkHost();
          if (host && !pingData.targets.length) renderNetwork(host);
        }
        networkRetryAt = Date.now() + Math.min(30000, 2000 * (2 ** Math.min(networkFailureCount - 1, 4)));
        scheduleNetworkRetry();
      } finally {
        clearTimeout(timeout);
        networkLoadPromise = null;
      }
    })();
    return networkLoadPromise;
  }



  // 回程路由：主页打开时探测一次，只显示一串箭头，不画地图。
  let routeLoaded = false;
  let routeData = null;
  let routeLoading = false;
  let routeRetryAt = 0;

  function ensureRouteHost() {
    const view = document.querySelector('#view');
    if (!view) return null;
    let host = document.querySelector('#route-map-host');
    if (!host) {
      host = document.createElement('div');
      host.id = 'route-map-host';
      host.className = 'route-map-host';
    }
    const anchor = document.querySelector('#network-quality-host') || view;
    if (host.parentNode !== anchor.parentNode || !(anchor.compareDocumentPosition(host) & Node.DOCUMENT_POSITION_FOLLOWING)) {
      anchor.insertAdjacentElement('afterend', host);
    }
    return host;
  }

  // 地图用中国常用样式：以 150°E 为中央经线，中国在左、太平洋居中、美洲在右。
  // 地图左右边缘是西经 30°，跨过边缘的陆地和路由都在边缘处切开，不横穿整张图。
  const ROUTE_W = 1000, ROUTE_H = 500;
  function routeSx(lon) { return ((lon + 30) % 360 + 360) % 360; }
  function routePx(sx) { return sx / 360 * ROUTE_W; }
  function routePy(lat) { return (85 - lat) / 145 * ROUTE_H; }
  function routeGrat() {
    let d = '';
    for (let lon = -180; lon < 180; lon += 30) d += `M${routePx(routeSx(lon))},0V${ROUTE_H}`;
    for (let lat = -60; lat <= 90; lat += 30) d += `M0,${routePy(lat)}H${ROUTE_W}`;
    return d;
  }
  // 把一组经纬点展开成连续的横坐标（相邻两点差值不超过 180°），
  // 避免跨过地图边缘的线在输出坐标里横穿整张图。
  function routeUnwrap(pts) {
    const out = [];
    let offset = 0, prevU = null;
    pts.forEach(([lon, lat]) => {
      let u = routeSx(lon) + offset;
      if (prevU !== null) {
        while (u - prevU > 180) { u -= 360; offset -= 360; }
        while (u - prevU < -180) { u += 360; offset += 360; }
      }
      out.push([u, lat]);
      prevU = u;
    });
    return out;
  }
  // 陆地：展开后按需平移绘制，超出地图的部分由 clipPath 切掉，格陵兰/南极洲不会拉出横穿线。
  function routeLand() {
    let out = '';
    LAND.forEach(poly => {
      if (poly.length < 3) return;
      const pts = routeUnwrap(poly);
      let umin = Infinity, umax = -Infinity;
      pts.forEach(([u]) => { if (u < umin) umin = u; if (u > umax) umax = u; });
      [0, -360, 360].forEach(shift => {
        if (umax < -shift || umin >= -shift + 360) return;
        out += `<path class="route-land" clip-path="url(#route-clip)" d="M${pts.map(([u, lat]) => routePx(u + shift).toFixed(1) + ',' + routePy(lat).toFixed(1)).join('L')}Z"/>`;
      });
    });
    return out;
  }
  // 路由：展开后按地图边缘切开，每段单独画，不横穿整张图。
  function routeSplit(hops) {
    const pts = routeUnwrap(hops.map(h => [h.lon, h.lat]));
    const segs = [];
    let cur = [];
    let prevU = null, prevLat = null;
    pts.forEach(([u, lat]) => {
      if (prevU === null) {
        cur = [[((u % 360) + 360) % 360, lat]];
        prevU = u; prevLat = lat;
        return;
      }
      const dir = u >= prevU ? 1 : -1;
      let k = dir > 0 ? Math.floor(prevU / 360) + 1 : Math.ceil(prevU / 360) - 1;
      while ((dir > 0 && 360 * k < u - 1e-9) || (dir < 0 && 360 * k > u + 1e-9)) {
        const cutU = 360 * k;
        const t = (cutU - prevU) / (u - prevU);
        const latEdge = prevLat + (lat - prevLat) * t;
        cur.push([dir > 0 ? 360 : 0, latEdge]);
        segs.push(cur);
        cur = [[dir > 0 ? 0 : 360, latEdge]];
        prevU = cutU; prevLat = latEdge;
        k += dir;
      }
      cur.push([((u % 360) + 360) % 360, lat]);
      prevU = u; prevLat = lat;
    });
    if (cur.length) segs.push(cur);
    return segs;
  }
  // 直线连点：曲线在重合点/折返点会算出跑偏的控制点、绕出圈来，直线不会。
  function routePath(pts) {
    if (pts.length < 2) return '';
    return pts.map((pt, i) => (i === 0 ? 'M' : 'L') + pt[0].toFixed(1) + ',' + pt[1].toFixed(1)).join('');
  }

  function routeTCls(ms) { return ms < 100 ? 'tg' : ms <= 200 ? 'to' : 'tr'; }

  function renderRouteMap(card, data) {
    const hops = data.hops || [];
    if (hops.length < 2) {
      card.innerHTML = `<div class="section-head"><h2>回程路由</h2></div><div class="sub">未探测到路由数据</div>`;
      return;
    }
    const total = Number(hops[hops.length - 1].ms) || 0;
    const head = `<div class="route-head"><span class="t">回程路由</span><span class="s"><b>${hops.length - 1} 跳</b> · 往返 <b>${total.toFixed(0)} ms</b></span></div><div class="route-body">`;
    // 地图只画能定位的跳；少于 2 个点就只显示箭头串。
    const mapHops = hops.filter(h => h.lat && h.lon);
    let map = '';
    if (typeof LAND !== 'undefined' && mapHops.length >= 2) {
      let svg = `<clipPath id="route-clip"><rect width="1000" height="500"/></clipPath><path class="route-grat" d="${routeGrat()}"/>${routeLand()}`;
      mapHops.forEach(h => { h.sx = routeSx(h.lon); });
      routeSplit(mapHops).forEach(seg => {
        const pts = seg.map(([sx, lat]) => [routePx(sx), routePy(lat)]);
        const d = routePath(pts);
        svg += `<path class="route-line" d="${d}"/><path class="route-flow" d="${d}"/>`;
      });
      const labeled = [];
      let labelCount = 0;
      mapHops.forEach((h, i) => {
        const x = routePx(h.sx), y = routePy(h.lat);
        const c = routeTCls(h.ms), col = c === 'tg' ? '#2e9e6b' : c === 'to' ? '#96650f' : '#c23a22';
        const isFirst = i === 0, isLast = i === mapHops.length - 1;
        const fill = isFirst ? '#e85d3d' : isLast ? '#1d1a16' : col;
        svg += `<circle class="route-hop" cx="${x.toFixed(1)}" cy="${y.toFixed(1)}" r="${isFirst || isLast ? 8 : 7}" fill="${fill}"><title>${window.esc(h.name)} · ${(Number(h.ms)||0).toFixed(1)} ms</title></circle>`;
        const anchor = x > 880 ? 'end' : 'start', tx = x > 880 ? x - 12 : x + 12;
        if (isFirst) {
          const ly = 26, dy = y + ly;
          svg += `<text class="route-lbl" x="${tx.toFixed(1)}" y="${dy.toFixed(1)}" text-anchor="${anchor}">服务器</text>`;
          labeled.push({ x, y, ly });
          labelCount += 1;
          return;
        }
        // 终点始终标名；若与已标点太近，翻到另一侧、改放左边，避免重叠。
        if (isLast) {
          let ly = (labelCount % 2 === 0) ? 26 : -16;
          let anchor2 = anchor, tx2 = tx;
          let near = null, nearD = 1e9;
          labeled.forEach(q => { const d = Math.hypot(q.x - x, q.y - y); if (d < 20 && d < nearD) { near = q; nearD = d; } });
          if (near) {
            ly = -near.ly;
            if (x > 150) { anchor2 = 'end'; tx2 = x - 12; }
          }
          const dy = y + ly;
          svg += `<text class="route-lbl" x="${tx2.toFixed(1)}" y="${dy.toFixed(1)}" text-anchor="${anchor2}">你的位置</text>`;
          svg += `<text class="route-sub" x="${tx2.toFixed(1)}" y="${(dy + 13).toFixed(1)}" text-anchor="${anchor2}">${(Number(h.ms)||0).toFixed(1)} ms</text>`;
          labeled.push({ x, y, ly });
          labelCount += 1;
          return;
        }
        // 中间跳：挤在一起的不标，只留地名、不标数字。
        if (labeled.some(q => Math.hypot(q.x - x, q.y - y) < 20)) return;
        const ly = (labelCount % 2 === 0) ? 26 : -16, dy = y + ly;
        svg += `<text class="route-lbl" x="${tx.toFixed(1)}" y="${dy.toFixed(1)}" text-anchor="${anchor}">${window.esc(h.name)}</text>`;
        svg += `<text class="route-sub" x="${tx.toFixed(1)}" y="${(dy + 13).toFixed(1)}" text-anchor="${anchor}">${(Number(h.ms)||0).toFixed(1)} ms</text>`;
        labeled.push({ x, y, ly });
        labelCount += 1;
      });
      map = `<div class="mapwrap"><svg viewBox="0 0 1000 500">${svg}</svg></div>`;
    }
    const chain = hops.map((hop, i) => {
      const name = `<b>${window.esc(hop.name)}</b>`;
      const ms = i === 0 ? '' : ` <span class="ms ${routeTCls(hop.ms)}">${(Number(hop.ms)||0).toFixed(1)} ms</span>`;
      const doubt = hop.doubt ? ' <span class="doubt">位置存疑</span>' : '';
      return `<span>${name}${ms}${doubt}</span>`;
    }).join('<span class="arr">→</span>');
    card.innerHTML = head + map
      + `<div class="pathline">${chain}</div>`
      + `<div class="foot2"><div class="legend"><span><i class="g"></i>&lt;100ms</span><span><i class="o"></i>100–200ms</span><span><i class="r"></i>&gt;200ms</span></div></div></div>`;
  }

  let landPromise = null;
  function ensureLand() {
    if (typeof LAND !== 'undefined') return Promise.resolve();
    if (!landPromise) {
      landPromise = new Promise(resolve => {
        const el = document.createElement('script');
        el.src = '/assets/world-land.js';
        el.onload = resolve;
        el.onerror = resolve;
        document.head.appendChild(el);
      });
    }
    return landPromise;
  }

  async function loadRouteMap() {
    if (routeLoading || Date.now() < routeRetryAt) return;
    const host = ensureRouteHost();
    if (!host) return;
    let card = host.querySelector('.route-map-card');
    if (!card) {
      card = document.createElement('section');
      card.className = 'card section route-map-card route-card';
      host.append(card);
    }
    if (routeLoaded) {
      if (routeData && !card.innerHTML) renderRouteMap(card, routeData);
      return;
    }
    card.innerHTML = `<div class="section-head"><h2>回程路由</h2></div><div class="sub">正在探测路由…</div>`;
    routeLoading = true;
    try {
      const [response] = await Promise.all([
        fetch('/api/route', { credentials: 'same-origin', cache: 'no-store', signal: timeoutSignal(20000) }),
        ensureLand(),
      ]);
      const data = await response.json();
      if (!response.ok || data.error) throw new Error(data.error || ('探测失败：' + response.status));
      routeData = data;
      renderRouteMap(card, data);
      routeLoaded = true;
    } catch (error) {
      routeRetryAt = Date.now() + 60000;
      card.innerHTML = `<div class="section-head"><h2>回程路由</h2></div><div class="sub">${window.esc(error.message)}</div>`;
    } finally {
      routeLoading = false;
    }
  }

  window.viewDashboard = function overviewDashboard() {
    originalDashboard();
    const host = ensureNetworkHost();
    if (!host) return;
    // 网络质量卡只在首次挂载时渲染一次：仪表盘每 2 秒刷新都会跑这个
    // 包装，无条件重绘会把整张 SVG 图表和切换按钮反复重建，点按还可
    // 能点空。卡已挂上时（2 秒 tick）什么都不做；切页回来时卡已被销
    // 毁，会重新挂载并拉一次数据。
    if (!host.querySelector('.network-quality-card')) {
      renderNetwork(host);
    }
    loadNetwork();
    loadRouteMap();
  };

  function renderSettingsTargets() {
    const card = document.querySelector('.ping-settings-card');
    if (!card || card.dataset.bound) return;
    card.dataset.bound = '1';
    card.querySelector('#ping-target-form').onsubmit = async event => {
      event.preventDefault();
      const data = Object.fromEntries(new FormData(event.target));
      const submitButton = event.target.querySelector('[type=submit]');
      if (submitButton?.disabled) return;
      if (submitButton) submitButton.disabled = true;
      try {
        const response = await fetch('/api/network-quality/targets', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(data), signal: timeoutSignal(20000) });
        const text = await response.text();
        let body = {};
        try { body = text ? JSON.parse(text) : {}; } catch {}
        if (!response.ok) throw Error(body.error || text || '添加失败');
        event.target.reset(); toast('监测目标已添加'); loadTargetList(card);
        networkNextRefreshAt = 0; loadNetwork();
      } catch (error) { toast(error.message); } finally { if (submitButton) submitButton.disabled = false; }
    };
    loadTargetList(card);
  }

  async function loadTargetList(card) {
    try {
      const response = await fetch('/api/network-quality', { credentials: 'same-origin', signal: timeoutSignal(15000) });
      if (!response.ok) throw new Error('监测目标读取失败');
      const data = await response.json();
      const list = card.querySelector('#ping-target-list');
      const targets = data.targets || [];
      list.innerHTML = targets.map(target => `<div class="nq-target-row"><div class="nq-target-meta"><b>${window.esc(target.name)}</b><small>${window.esc(target.address)}</small></div><button class="alt" data-delete-ping="${window.esc(target.id)}">删除</button></div>`).join('') || '<div class="nq-empty">尚未添加监测目标</div>';
      list.querySelectorAll('[data-delete-ping]').forEach(button => button.onclick = async () => {
        if (!confirm('确定删除这个监测目标及其历史数据吗？')) return;
        try {
          const response = await fetch('/api/network-quality/targets/' + encodeURIComponent(button.dataset.deletePing), { method: 'DELETE', signal: timeoutSignal(20000) });
          if (!response.ok) {
            const text = await response.text();
            let body = {};
            try { body = text ? JSON.parse(text) : {}; } catch {}
            throw Error(body.error || text || '删除失败');
          }
          loadTargetList(card);
          networkNextRefreshAt = 0; loadNetwork();
        } catch (error) { toast(error.message || '删除失败'); }
      });
    } catch {
      const list = card.querySelector('#ping-target-list');
      if (list && !list.innerHTML) list.innerHTML = '<div class="nq-empty">监测目标读取失败</div>';
    }
  }

  window.viewSettings = function () { originalSettings(); renderSettingsTargets(); };
  // index.html already starts the initial load(). Calling go() here caused a
  // second complete dashboard render and made the network card arrive late.
  // Start the data request early; viewDashboard will mount the result when the
  // initial dashboard render completes.
  loadNetwork();
  loadRouteMap();
  // 注意：网络质量卡故意不轮询——每次打开仪表盘时挂载渲染一次即可，
  // 不要在这里加 setInterval 把它拉回来。
})();
