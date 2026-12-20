/* Design reminder: client creation remains concise; subscription paths are randomized by default and expiry uses an explicit duration picker rather than a date calendar. */
(() => {
  function subscriptionID(client) {
    const username = encodeURIComponent(client.username || '');
    if (!client.subscriptionSuffix) return username;
    return `${encodeURIComponent(client.subscriptionSuffix)}/${username}`;
  }

  function subscriptionLink(client) {
    return `${window.dash.subscriptionBaseURL || ''}/${subscriptionID(client)}`;
  }

  function expiryPicker(existing) {
    const current = existing?.expiresAt ? `<div class="expiry-current"><span>当前到期日</span><b>${window.esc(existing.expiresAt)}</b><label><input type="radio" name="expiryUnit" value="keep" checked> 保留</label></div>` : '';
    const unit = existing?.expiresAt ? 'keep' : 'none';
    const duration = (name, unitName, label) => `<label class="expiry-option"><input class="expiry-amount" type="number" name="${name}" min="1" max="9999" placeholder="填写数量" aria-label="填写${label}数" inputmode="numeric" onfocus="this.closest('label').querySelector('[type=radio]').checked=true" oninput="this.closest('label').querySelector('[type=radio]').checked=true"><span class="expiry-unit"><input type="radio" name="expiryUnit" value="${unitName}"><b>${label}</b></span></label>`;
    return `<div class="expiry-picker"><div class="expiry-heading"><div><b>有效期</b></div></div>${current}<div class="expiry-options expiry-duration-options"><label class="expiry-unlimited"><input type="radio" name="expiryUnit" value="none" ${unit === 'none' ? 'checked' : ''}>不限</label>${duration('expiryYear', 'year', '年')}${duration('expiryMonth', 'month', '月')}${duration('expiryDay', 'day', '日')}</div></div>`;
  }

  window.clientModal = function clientModal(existing) {
    const boundIds = existing?.inboundIds || [];
    // 编辑时已绑定的暂停入站也要列出，否则保存会把绑定丢掉；
    // 入站全暂停时已有客户端仍可进编辑。新建客户端只列启用的。
    const enabled = (window.state.inbounds || []).filter(
      (inbound) => inbound.enabled || (existing && boundIds.includes(inbound.id)),
    );
    if (!enabled.length && !existing) {
      window.toast('请先创建并启用入站');
      window.go('inbounds');
      return;
    }
    const randomOn = !existing || Boolean(existing.subscriptionSuffix);
    const randomOption = `<div class="access-toggle"><div><b>随机订阅标识</b></div><label class="switch" title="随机订阅标识"><input type="checkbox" name="randomSubscriptionSuffix" ${randomOn ? 'checked' : ''}><span></span></label></div>`;
    const speedOn = Boolean(existing?.speedLimitEnabled);
    const speedOption = `<div class="access-toggle"><div><b>限速 · 100 KB/s</b></div><label class="switch" title="限速"><input type="checkbox" name="speedLimit" ${speedOn ? 'checked' : ''}><span></span></label></div>`;
    window.openModal(`<h2>${existing ? '编辑客户端' : '新增客户端'}</h2><form id="clientForm" class="fields"><label>用户名<input name="username" required pattern="[A-Za-z0-9_-]{3,32}" value="${window.esc(existing?.username || '')}" placeholder="3–32 位字母、数字、下划线或连字符"></label><label class="full">绑定入站<div class="badges" style="margin-top:7px">${enabled.map((inbound) => `<label class="badge" title="${window.esc(inbound.name)}"><input type="checkbox" name="inbound" value="${inbound.id}" ${!existing || boundIds.includes(inbound.id) ? 'checked' : ''} style="width:auto;margin:0 5px 0 0"> ${window.esc(inbound.name)} · ${window.esc(window.protocolName(inbound.type))}${inbound.enabled ? '' : ' · 已暂停'}</label>`).join('') || '<span class="badge">暂无入站</span>'}</div></label>${randomOption}${speedOption}<label>总流量上限（GiB）<input name="total" type="number" min="0" step="any" value="${existing ? Number(((existing.totalLimitBytes || 0) / 1073741824).toFixed(6)) : 0}"></label><label>自然月流量（GiB）<input name="monthly" type="number" min="0" step="any" value="${existing ? Number(((existing.monthlyLimitBytes || 0) / 1073741824).toFixed(6)) : 0}"></label><label>自然日流量（GiB）<input name="daily" type="number" min="0" step="any" value="${existing ? Number(((existing.dailyLimitBytes || 0) / 1073741824).toFixed(6)) : 0}"></label>${expiryPicker(existing)}<label>同时在线 IP 数<input name="maxOnlineIps" type="number" min="0" step="1" value="${existing?.maxOnlineIps || 0}"></label></form><div class="dialog-actions"><button class="alt" onclick="closeModal()">取消</button><button class="primary" onclick="document.querySelector('#clientForm').requestSubmit()">${existing ? '保存修改' : '创建客户端'}</button></div>`);
    document.querySelector('#clientForm').onsubmit = async (event) => {
      event.preventDefault();
      const submitButton = document.querySelector('.dialog-actions .primary');
      if (submitButton?.disabled) return;
      if (submitButton) submitButton.disabled = true;
      try {
        const form = new FormData(event.target);
        const input = Object.fromEntries(form);
        input.inboundIds = form.getAll('inbound');
        if (!input.inboundIds.length) throw new Error('至少选择一个入站');
        input.totalLimitBytes = Math.round(Number(input.total || 0) * 1073741824);
        input.monthlyLimitBytes = Math.round(Number(input.monthly || 0) * 1073741824);
        input.dailyLimitBytes = Math.round(Number(input.daily || 0) * 1073741824);
        input.maxOnlineIps = Number(input.maxOnlineIps || 0);
        input.expiryUnit = form.get('expiryUnit');
        input.expiryAmount = input.expiryUnit === 'year' ? Number(form.get('expiryYear')) : input.expiryUnit === 'month' ? Number(form.get('expiryMonth')) : input.expiryUnit === 'day' ? Number(form.get('expiryDay')) : 0;
        if (['year', 'month', 'day'].includes(input.expiryUnit) && (!Number.isInteger(input.expiryAmount) || input.expiryAmount < 1 || input.expiryAmount > 9999)) throw new Error('请填写有效期数量（1–9999）');
        input.randomSubscriptionSuffix = form.get('randomSubscriptionSuffix') === 'on';
        input.speedLimitEnabled = form.get('speedLimit') === 'on';
        input.speedLimitKBps = existing?.speedLimitKBps || 0;
        const client = await window.api(existing ? `/api/clients/${existing.id}` : '/api/clients', {method: existing ? 'PATCH' : 'POST', body: JSON.stringify(input)});
        window.closeModal();
        await window.load();
        window.clientDetail(existing?.id || client.id);
        window.toast(existing ? '客户端已保存' : '客户端已创建');
      } catch (error) {
        if (submitButton) submitButton.disabled = false;
        window.toast(error.message);
      }
    };
  };

  window.clientDetail = function clientDetail(id) {
    const client = (window.state.clients || []).find((item) => item.id === id);
    if (!client) return;
    const link = subscriptionLink(client);
    window.openModal(`<h2>${window.esc(client.username)}</h2><div class="detail-grid"><div><span>绑定入站</span><b>${(client.inboundIds || []).length} 个</b></div><div><span>状态</span><b class="${client.paused ? 'red' : 'green'}">${client.paused ? '已暂停' : '正常'}</b></div><div><span>累计流量</span><b>${window.bytes(client.usedBytes)} / ${client.totalLimitBytes ? window.bytes(client.totalLimitBytes) : '不限'}</b></div><div><span>累计上传 / 下载</span><b>↑ ${window.bytes(client.uploadBytes)} · ↓ ${window.bytes(client.downloadBytes)}</b></div><div><span>本月流量</span><b>${window.bytes(client.monthlyUsedBytes)} / ${client.monthlyLimitBytes ? window.bytes(client.monthlyLimitBytes) : '不限'}</b></div><div><span>本日流量</span><b>${window.bytes(client.dailyUsedBytes)} / ${client.dailyLimitBytes ? window.bytes(client.dailyLimitBytes) : '不限'}</b></div><div><span>有效期</span><b>${window.esc(client.expiresAt || '不限')}</b></div><div><span>在线 IP 限制</span><b>${client.maxOnlineIps || '不限'}</b></div></div><div class="subscription" id="subLink">${window.esc(link)}</div><div class="item-actions" style="margin-top:14px"><button class="alt" onclick="copySub()">复制订阅</button><button class="alt" onclick="openSubscription('${client.username}')">查看订阅</button><button class="alt" onclick="clientAction('${client.id}','${client.paused ? 'resume' : 'pause'}')">${client.paused ? '恢复' : '暂停'}</button><button class="alt" onclick="clientAction('${client.id}','reset')">重置流量</button><button class="danger" onclick="clientAction('${client.id}','delete')">删除</button></div><div class="dialog-actions"><button class="alt" onclick="closeModal()">关闭</button></div>`);
  };

  window.openSubscription = function openSubscription(username) {
    const clients = window.state.clients || [];
    const client = clients.find((item) => item.username === username);
    if (!client) {
      window.toast('未找到客户端订阅地址');
      return;
    }
    window.open(subscriptionLink(client), '_blank', 'noopener');
  };
})();
