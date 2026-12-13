/* Design reminder: add TUIC without expanding the user’s mental load. Certificate, TLS, UUID, password and safe transport defaults are automatic. */
(() => {
  function fields(type, existing) {
    if (type !== 'tuic') return window.protocolFields(type, existing);
    return `<div class="access-toggle"><div><b>使用自签证书</b></div><label class="switch" title="使用自签证书"><input type="checkbox" name="selfSignedCert" ${existing?.selfSignedCert ? 'checked' : ''}><span></span></label></div>`;
  }

  let currentExisting = null;
  window.switchInboundProtocol = function switchInboundProtocol(value) {
    const form = document.querySelector('#inboundForm');
    const draft = {};
    if (form) {
      const f = new FormData(form);
      draft.name = f.get('name') || undefined;
      draft.port = Number(f.get('port')) || undefined;
      draft.useIPv6 = f.get('useIPv6') === 'on';
      draft.selfSignedCert = f.get('selfSignedCert') === 'on';
      draft.obfsEnabled = f.get('obfsEnabled') === 'on';
      draft.obfsPassword = draft.obfsEnabled ? (currentExisting?.obfsPassword || '') : '';
      draft.handshakeServer = f.get('handshakeServer') || currentExisting?.handshakeServer || '';
      draft.sni = f.get('sni') || draft.handshakeServer;
    }
    window.inboundModal({ ...currentExisting, ...draft }, value);
  };

  window.inboundModal = function inboundModalWithTUIC(existing, forcedType) {
    currentExisting = existing || null;
    const type = forcedType || existing?.type || 'reality';
    const protocols = [['reality', 'VLESS Reality'], ['hysteria2', 'Hysteria2'], ['shadowsocks2022', 'Shadowsocks 2022'], ['tuic', 'TUIC']];
    window.openModal(`<h2>${existing?.id ? '编辑入站' : '新增入站'}</h2><div class="protocols tuic-protocols">${protocols.map(([value, label]) => `<button class="protocol ${type === value ? 'on' : ''}" type="button" ${existing?.id && type !== value ? 'disabled title="编辑时不能更换协议，请新建入站"' : `onclick="switchInboundProtocol('${value}')"`}>${label}</button>`).join('')}</div><form class="fields" id="inboundForm"><label>名称<input name="name" required maxlength="64" value="${window.esc(existing?.name || window.protocolName(type))}"></label><label>监听端口<input name="port" type="number" required min="1024" max="65535" value="${existing?.port || Math.floor(20000 + Math.random() * 35000)}"></label><div class="ipv6-choice"><div><b>使用 IPv6 分享地址</b><small>服务器有公网 IPv6 时，在订阅节点中优先使用 IPv6 地址</small></div><label class="switch" title="使用 IPv6 分享地址"><input type="checkbox" name="useIPv6" ${existing?.useIPv6 ? 'checked' : ''}><span></span></label></div><div id="protocolFields" class="full">${fields(type, existing || {})}</div></form><div class="dialog-actions"><button class="alt" onclick="closeModal()">取消</button><button class="primary" onclick="document.querySelector('#inboundForm').requestSubmit()">${existing?.id ? '保存修改' : '创建入站'}</button></div>`);
    if (type === 'reality') window.renderSNIRows();
    document.querySelector('#inboundForm').onsubmit = async (event) => {
      event.preventDefault();
      const submitButton = document.querySelector('.dialog-actions .primary');
      if (submitButton?.disabled) return;
      if (submitButton) submitButton.disabled = true;
      try {
        const form = new FormData(event.target);
        const input = Object.fromEntries(form);
        input.type = type;
        input.port = Number(input.port);
        input.handshakePort = Number(existing?.handshakePort || input.handshakePort || 443);
        if (type === 'reality' && input.handshakeServer) input.sni = input.handshakeServer.trim();
        input.useIPv6 = form.get('useIPv6') === 'on';
        input.listen = input.useIPv6 ? '::' : '0.0.0.0';
        input.selfSignedCert = form.get('selfSignedCert') === 'on';
        const obfsOn = form.get('obfsEnabled') === 'on';
        input.obfsPassword = obfsOn ? ((existing && existing.obfsPassword) || window.randomHex(16)) : '';
        input.upMbps = Number(existing?.upMbps || input.upMbps || 0);
        input.downMbps = Number(existing?.downMbps || input.downMbps || 0);
        delete input.obfsEnabled;
        const created = await window.api(existing?.id ? `/api/inbounds/${existing.id}` : '/api/inbounds', {method: existing?.id ? 'PATCH' : 'POST', body: JSON.stringify(input)});
        window.closeModal();
        await window.load();
        window.toast(existing?.id ? '入站已保存' : '入站已创建');
        if (!existing?.id && created?.id) window.go('inbounds');
      } catch (error) {
        if (submitButton) submitButton.disabled = false;
        window.toast(error.message);
      }
    };
  };
})();
