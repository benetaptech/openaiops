/* ============================================================================
 * VMware 虚拟机页（资源 ▸ 虚拟机 ▸ VMware 区块）
 *   - 服务端直连 vCenter / 独立 ESXi 采集清单，无需在被纳管端装 Agent
 *   - 连接管理：新增 / 编辑 / 测试 / 删除 / 立即同步（admin）
 *   - 清单：按连接分组的 VM 表格，状态圆点 + IP + 资源配额
 * 样式经 <style> 注入（CSP 允许 style 'unsafe-inline'）；事件全部委托，
 * 不使用内联 onclick。对老浏览器/缺失字段优雅降级。
 * ========================================================================== */

const vmwT = (k, fb) => (typeof I18N !== "undefined" && I18N.t ? I18N.t(k, fb) : fb);

let VMW_CONNS = [];
let VMW_INVENTORIES = [];
let VMW_FILTER = "";

/* ---------- 样式 ---------- */
(function vmwInjectStyle() {
  if (document.getElementById("vmwStyle")) return;
  const st = document.createElement("style");
  st.id = "vmwStyle";
  st.textContent = `
  .vmw-block{margin-top:22px;border-top:1px solid var(--border,#e5e7eb);padding-top:14px}
  .vmw-select{background:var(--panel,#fff);color:var(--text,#1f2937);border:1px solid var(--border,#d1d5db);
    border-radius:6px;padding:5px 8px;font-size:12px;max-width:180px}
  .vmw-empty{padding:36px 16px;text-align:center;color:var(--muted,#6b7280);font-size:13px;
    background:var(--panel,#fff);border:1px dashed var(--border,#d1d5db);border-radius:8px}
  .vmw-empty b{display:block;color:var(--text,#374151);font-size:14px;margin-bottom:8px}
  .vmw-empty .btn{margin-top:14px}
  .vmw-table-wrap{overflow:auto;border:1px solid var(--border,#e5e7eb);border-radius:8px;background:var(--panel,#fff)}
  .vmw-table{width:100%;border-collapse:collapse;font-size:12px}
  .vmw-table th{position:sticky;top:0;background:var(--th-bg,#f3f4f6);text-align:left;
    padding:9px 10px;font-weight:600;color:var(--muted,#4b5563);white-space:nowrap}
  .vmw-table td{padding:8px 10px;border-top:1px solid var(--border,#f0f0f0);white-space:nowrap}
  .vmw-table tr:hover td{background:var(--hover-bg,#f9fafb)}
  .vmw-dot{display:inline-block;width:8px;height:8px;border-radius:50%;margin-right:6px;vertical-align:middle}
  .vmw-on{background:#16a34a}.vmw-off{background:#9ca3af}.vmw-susp{background:#f59e0b}.vmw-err{background:#dc2626}
  .vmw-conn-hd td{background:var(--th-bg,#f8fafc);font-weight:600;color:var(--text,#374151)}
  .vmw-sub{color:var(--muted,#6b7280);font-size:11px}
  .vmw-mask{position:fixed;inset:0;background:rgba(0,0,0,.45);display:flex;align-items:center;
    justify-content:center;z-index:9998}
  .vmw-modal{background:var(--panel,#fff);color:var(--text,#1f2937);border-radius:10px;
    width:min(760px,94vw);max-height:88vh;overflow:auto;padding:18px 20px;box-shadow:0 16px 48px rgba(0,0,0,.25)}
  .vmw-modal h3{margin:0 0 14px;font-size:16px}
  .vmw-row{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:10px 14px;margin-bottom:12px}
  .vmw-row label{display:block;font-size:11px;color:var(--muted,#6b7280);margin-bottom:4px}
  .vmw-row input,.vmw-row select{width:100%;box-sizing:border-box;padding:7px 9px;font-size:13px;
    border:1px solid var(--border,#d1d5db);border-radius:6px;background:var(--panel,#fff);color:var(--text,#1f2937)}
  .vmw-actions{display:flex;gap:6px;flex-wrap:wrap}
  .vmw-card{border:1px solid var(--border,#e5e7eb);border-radius:8px;padding:10px 12px;margin-bottom:10px}
  .vmw-card-head{display:flex;align-items:center;gap:8px;font-size:13px;font-weight:600}
  .vmw-card-head .vmw-actions{margin-left:auto}
  .vmw-ok{color:#16a34a}.vmw-bad{color:#dc2626}
  `;
  document.head.appendChild(st);
})();

/* ---------- 工具 ---------- */
function vmwEsc(s) {
  return String(s == null ? "" : s).replace(/[&<>"']/g, c => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"
  })[c]);
}
function vmwFmtMB(mb) {
  mb = +mb || 0;
  if (mb >= 1024) return (mb / 1024).toFixed(1) + " GB";
  return mb + " MB";
}
function vmwState(s) {
  const v = String(s || "").toUpperCase();
  if (v === "POWERED_ON") return { cls: "vmw-on", txt: "运行中" };
  if (v === "POWERED_OFF") return { cls: "vmw-off", txt: "已关机" };
  if (v === "SUSPENDED") return { cls: "vmw-susp", txt: "已挂起" };
  return { cls: "vmw-err", txt: s || "未知" };
}
function vmwTime(ts) {
  if (!ts) return "—";
  const d = new Date(+ts * 1000);
  return isNaN(d.getTime()) ? "—" : d.toLocaleString();
}
function vmwAPI() { return typeof API !== "undefined" ? API : "/api/v1"; }

/* ---------- 数据加载 ---------- */
async function vmwLoadConnections() {
  try {
    const r = await fetch(`${vmwAPI()}/admin/vmware/connections`, { credentials: "same-origin" });
    if (!r.ok) throw new Error("HTTP " + r.status);
    const d = await r.json();
    VMW_CONNS = d.connections || [];
  } catch (e) {
    VMW_CONNS = [];
    console.warn("VMware 连接列表加载失败", e);
  }
}

async function vmwLoadInventories() {
  try {
    const q = VMW_FILTER ? "?connection=" + encodeURIComponent(VMW_FILTER) : "";
    const r = await fetch(`${vmwAPI()}/vmware/list${q}`, { credentials: "same-origin" });
    if (!r.ok) throw new Error("HTTP " + r.status);
    const d = await r.json();
    VMW_INVENTORIES = d.inventories || [];
  } catch (e) {
    VMW_INVENTORIES = [];
    console.warn("VMware 清单加载失败", e);
  }
}

/* ---------- 渲染 ---------- */
function vmwRenderSelector() {
  const sel = document.getElementById("vmwConnSelect");
  if (!sel) return;
  const cur = sel.value;
  sel.innerHTML = `<option value="">${vmwEsc(vmwT("vmware.all_connections", "全部连接"))}</option>` +
    VMW_CONNS.map(c => `<option value="${vmwEsc(c.id)}">${vmwEsc(c.name || c.host)}</option>`).join("");
  sel.value = cur && VMW_CONNS.some(c => c.id === cur) ? cur : "";
  VMW_FILTER = sel.value;
}

function vmwRenderPanel() {
  const panel = document.getElementById("vmwarePanel");
  if (!panel) return;
  if (!VMW_CONNS.length) {
    panel.innerHTML = `<div class="vmw-empty">
      <b>${vmwEsc(vmwT("vmware.empty_title", "暂无 VMware 连接"))}</b>
      <div>${vmwEsc(vmwT("vmware.empty_desc", "添加 vCenter 或 vSphere ESXi 连接后，即可自动纳管虚拟机清单（无需在宿主机安装 Agent）。"))}</div>
      <button class="btn sm primary" data-vmw="open-connections">${vmwEsc(vmwT("vmware.add", "添加连接"))}</button>
    </div>`;
    return;
  }
  if (!VMW_INVENTORIES.length) {
    panel.innerHTML = `<div class="vmw-empty">
      <b>${vmwEsc(vmwT("vmware.no_data_title", "尚未采集到虚拟机"))}</b>
      <div>${vmwEsc(vmwT("vmware.no_data_desc", "连接已保存，等待首次采集完成；也可点击「立即同步」手动触发。"))}</div>
      <button class="btn sm" data-vmw="sync">${vmwEsc(vmwT("vmware.sync", "立即同步"))}</button>
    </div>`;
    return;
  }
  let html = `<div class="vmw-table-wrap"><table class="vmw-table"><thead><tr>
    <th>${vmwEsc(vmwT("vmware.col_name", "虚拟机"))}</th>
    <th>${vmwEsc(vmwT("vmware.col_state", "状态"))}</th>
    <th>${vmwEsc(vmwT("vmware.col_host", "宿主机"))}</th>
    <th>${vmwEsc(vmwT("vmware.col_ip", "IP 地址"))}</th>
    <th>${vmwEsc(vmwT("vmware.col_cpu", "CPU"))}</th>
    <th>${vmwEsc(vmwT("vmware.col_mem", "内存"))}</th>
    <th>${vmwEsc(vmwT("vmware.col_os", "客户机系统"))}</th>
    <th>${vmwEsc(vmwT("vmware.col_updated", "更新于"))}</th>
  </tr></thead><tbody>`;
  for (const inv of VMW_INVENTORIES) {
    const vms = inv.vms || [];
    const conn = VMW_CONNS.find(c => c.id === inv.connection_id);
    const label = conn ? (conn.name || conn.host) : (inv.connection_name || inv.connection_id);
    html += `<tr class="vmw-conn-hd"><td colspan="8">
      ${vmwEsc(label)} <span class="vmw-sub">· ${vmwEsc(inv.type || "")} · ${vms.length} VMs · ${vmwTime(inv.updated_at)}</span>
      ${inv.last_error ? `<span class="vmw-bad"> · ${vmwEsc(inv.last_error)}</span>` : ""}
    </td></tr>`;
    if (!vms.length) {
      html += `<tr><td colspan="8" class="vmw-sub">${vmwEsc(vmwT("vmware.no_vm", "该连接暂无虚拟机"))}</td></tr>`;
      continue;
    }
    for (const vm of vms) {
      const st = vmwState(vm.power_state);
      const mem = vm.used_mem_mb ? `${vmwFmtMB(vm.used_mem_mb)} / ${vmwFmtMB(vm.memory_mb)}` : vmwFmtMB(vm.memory_mb);
      html += `<tr>
        <td>${vmwEsc(vm.name)}<div class="vmw-sub">${vmwEsc(vm.hostname || vm.uuid || vm.id || "")}</div></td>
        <td><span class="vmw-dot ${st.cls}"></span>${vmwEsc(st.txt)}</td>
        <td>${vmwEsc(vm.host_name || "—")}</td>
        <td>${vmwEsc((vm.ip_addresses || []).join(", ") || "—")}</td>
        <td>${vmwEsc(vm.cpu_count || "—")}</td>
        <td>${vmwEsc(mem)}</td>
        <td>${vmwEsc(vm.guest_os || "—")}</td>
        <td>${vmwTime(inv.updated_at)}</td>
      </tr>`;
    }
  }
  html += "</tbody></table></div>";
  panel.innerHTML = html;
}

async function loadVMwarePanel() {
  await vmwLoadConnections();
  vmwRenderSelector();
  await vmwLoadInventories();
  vmwRenderPanel();
}

/* ---------- 连接管理弹窗 ---------- */
function vmwCloseModal() {
  const m = document.getElementById("vmwMask");
  if (m) m.remove();
}

function vmwConnCardHTML(c) {
  const status = c.last_error
    ? `<span class="vmw-bad">${vmwEsc(c.last_error)}</span>`
    : `<span class="vmw-ok">${c.enabled ? vmwEsc(vmwT("vmware.enabled", "已启用")) : vmwEsc(vmwT("vmware.disabled", "已停用"))}</span>`;
  return `<div class="vmw-card">
    <div class="vmw-card-head">
      <span>${vmwEsc(c.name || c.host)}</span>
      <span class="vmw-sub">${vmwEsc(c.type || "")} · ${vmwEsc(c.host)}:${vmwEsc(c.port || 443)} · ${c.vm_count || 0} VMs</span>
      <span class="vmw-actions">
        <button class="btn sm" data-vmw-conn="sync" data-id="${vmwEsc(c.id)}">${vmwEsc(vmwT("vmware.sync", "同步"))}</button>
        <button class="btn sm" data-vmw-conn="edit" data-id="${vmwEsc(c.id)}">${vmwEsc(vmwT("common.edit", "编辑"))}</button>
        <button class="btn sm" data-vmw-conn="del" data-id="${vmwEsc(c.id)}">${vmwEsc(vmwT("common.delete", "删除"))}</button>
      </span>
    </div>
    <div class="vmw-sub">${status} · ${vmwEsc(vmwT("vmware.last_sync", "上次同步"))}: ${vmwTime(c.last_sync_at)}</div>
  </div>`;
}

function vmwFormHTML(c) {
  c = c || {};
  const editing = !!c.id;
  return `<form id="vmwForm">
    <input type="hidden" name="id" value="${vmwEsc(c.id || "")}">
    <div class="vmw-row">
      <div><label>${vmwEsc(vmwT("vmware.name", "名称"))} *</label><input name="name" required value="${vmwEsc(c.name || "")}"></div>
      <div><label>${vmwEsc(vmwT("vmware.type", "类型"))} *</label>
        <select name="type">
          <option value="vcenter" ${c.type === "vcenter" ? "selected" : ""}>vCenter Server</option>
          <option value="esxi" ${c.type === "esxi" ? "selected" : ""}>vSphere ESXi（独立主机）</option>
        </select>
      </div>
      <div><label>${vmwEsc(vmwT("vmware.host", "地址"))} *</label><input name="host" required placeholder="vcenter.example.com" value="${vmwEsc(c.host || "")}"></div>
      <div><label>${vmwEsc(vmwT("vmware.port", "端口"))}</label><input name="port" type="number" min="1" max="65535" value="${vmwEsc(c.port || 443)}"></div>
      <div><label>${vmwEsc(vmwT("vmware.username", "用户名"))} *</label><input name="username" required placeholder="Administrator@vsphere.local / root" value="${vmwEsc(c.username || "")}"></div>
      <div><label>${vmwEsc(vmwT("vmware.password", "密码"))}${editing ? "（留空保持原值）" : " *"}</label><input name="password" type="password" value=""></div>
      <div><label>${vmwEsc(vmwT("vmware.datacenter", "数据中心（可选）"))}</label><input name="datacenter" value="${vmwEsc(c.datacenter || "")}"></div>
      <div><label>${vmwEsc(vmwT("vmware.interval", "采集周期（秒，最小 60）"))}</label><input name="interval_sec" type="number" min="60" value="${vmwEsc(c.interval_sec || 300)}"></div>
    </div>
    <label style="font-size:12px;display:flex;gap:6px;align-items:center">
      <input type="checkbox" name="insecure_tls" ${c.insecure_tls ? "checked" : ""}>
      ${vmwEsc(vmwT("vmware.insecure", "跳过 TLS 证书校验（内网自签证书时勾选）"))}
    </label>
    <label style="font-size:12px;display:flex;gap:6px;align-items:center;margin-top:6px">
      <input type="checkbox" name="enabled" ${editing ? (c.enabled ? "checked" : "") : "checked"}>
      ${vmwEsc(vmwT("vmware.enabled", "启用定时采集"))}
    </label>
    <div id="vmwFormMsg" class="vmw-sub" style="margin-top:10px;min-height:18px"></div>
    <div class="vmw-actions" style="margin-top:8px">
      <button type="button" class="btn sm" data-vmw="test">${vmwEsc(vmwT("vmware.test", "测试连接"))}</button>
      <button type="submit" class="btn sm primary">${vmwEsc(vmwT("common.save", "保存"))}</button>
      <button type="button" class="btn sm" data-vmw="back">${vmwEsc(vmwT("common.back", "返回"))}</button>
    </div>
  </form>`;
}

function vmwShowConnections() {
  vmwCloseModal();
  const mask = document.createElement("div");
  mask.id = "vmwMask";
  mask.className = "vmw-mask";
  mask.innerHTML = `<div class="vmw-modal" role="dialog" aria-modal="true">
    <h3>${vmwEsc(vmwT("vmware.connections", "VMware 连接管理"))}
      <button class="btn sm" style="float:right" data-vmw="close">✕</button></h3>
    <div id="vmwList">${VMW_CONNS.length ? VMW_CONNS.map(vmwConnCardHTML).join("") :
      `<div class="vmw-sub">${vmwEsc(vmwT("vmware.no_conn", "尚未添加连接"))}</div>`}</div>
    <div class="vmw-actions" style="margin-top:12px">
      <button class="btn sm primary" data-vmw="add">${vmwEsc(vmwT("vmware.add", "添加连接"))}</button>
    </div>
  </div>`;
  document.body.appendChild(mask);
}

function vmwShowForm(c) {
  const box = document.querySelector("#vmwMask .vmw-modal");
  if (!box) return;
  box.innerHTML = `<h3>${c && c.id ? vmwEsc(vmwT("vmware.edit", "编辑连接")) : vmwEsc(vmwT("vmware.add", "添加连接"))}
    <button class="btn sm" style="float:right" data-vmw="close">✕</button></h3>` + vmwFormHTML(c);
}

function vmwFormData(form) {
  const fd = new FormData(form);
  return {
    id: fd.get("id") || "", name: fd.get("name"), type: fd.get("type"),
    host: fd.get("host"), port: +fd.get("port") || 443,
    username: fd.get("username"), password: fd.get("password") || "",
    datacenter: fd.get("datacenter") || "", interval_sec: +fd.get("interval_sec") || 300,
    insecure_tls: !!fd.get("insecure_tls"), enabled: !!fd.get("enabled"),
  };
}

function vmwMsg(text, bad) {
  const el = document.getElementById("vmwFormMsg");
  if (el) { el.textContent = text; el.className = bad ? "vmw-bad" : "vmw-ok"; }
}

async function vmwSubmit(form) {
  const data = vmwFormData(form);
  const editing = !!data.id;
  const url = editing ? `${vmwAPI()}/admin/vmware/connections/${encodeURIComponent(data.id)}` : `${vmwAPI()}/admin/vmware/connections`;
  try {
    const r = await fetch(url, {
      method: editing ? "PUT" : "POST", credentials: "same-origin",
      headers: { "Content-Type": "application/json" }, body: JSON.stringify(data),
    });
    const d = await r.json();
    if (!r.ok || d.error) throw new Error(d.error || ("HTTP " + r.status));
    vmwMsg(vmwT("vmware.saved", "已保存，正在采集…"), false);
    setTimeout(() => { vmwCloseModal(); loadVMwarePanel(); }, 700);
  } catch (e) { vmwMsg(e.message || String(e), true); }
}

async function vmwTest(form) {
  const data = vmwFormData(form);
  vmwMsg(vmwT("vmware.testing", "正在测试…"), false);
  try {
    const r = await fetch(`${vmwAPI()}/admin/vmware/connections/test`, {
      method: "POST", credentials: "same-origin",
      headers: { "Content-Type": "application/json" }, body: JSON.stringify(data),
    });
    const d = await r.json();
    vmwMsg(d.ok ? `${vmwT("vmware.test_ok", "连接成功")}: ${d.version || ""}` : `${vmwT("vmware.test_fail", "连接失败")}: ${d.error || ""}`, !d.ok);
  } catch (e) { vmwMsg(e.message || String(e), true); }
}

async function vmwSync(id) {
  const url = id
    ? `${vmwAPI()}/admin/vmware/connections/${encodeURIComponent(id)}/sync`
    : `${vmwAPI()}/admin/vmware/connections`;
  if (!id) {
    // 未指定 id 时逐个同步
    for (const c of VMW_CONNS.filter(x => x.enabled)) {
      await fetch(`${vmwAPI()}/admin/vmware/connections/${encodeURIComponent(c.id)}/sync`,
        { method: "POST", credentials: "same-origin" });
    }
  } else {
    await fetch(url, { method: "POST", credentials: "same-origin" });
  }
  await loadVMwarePanel();
}

async function vmwDelete(id) {
  if (!window.confirm(vmwT("vmware.confirm_delete", "确认删除该连接及其已采集清单？"))) return;
  await fetch(`${vmwAPI()}/admin/vmware/connections/${encodeURIComponent(id)}`,
    { method: "DELETE", credentials: "same-origin" });
  await vmwLoadConnections();
  vmwShowConnections();
  loadVMwarePanel();
}

/* ---------- 事件委托（CSP 禁内联脚本） ---------- */
document.addEventListener("click", async e => {
  const act = e.target.closest("[data-vmw]");
  if (act) {
    const a = act.getAttribute("data-vmw");
    if (a === "open-connections" || a === "add") { vmwShowConnections(); if (a === "add") vmwShowForm(null); return; }
    if (a === "close" || a === "back") {
      if (a === "back") vmwShowConnections(); else vmwCloseModal();
      return;
    }
    if (a === "test") { const f = document.getElementById("vmwForm"); if (f) vmwTest(f); return; }
    if (a === "sync") { await vmwSync(VMW_FILTER || null); return; }
  }
  const ca = e.target.closest("[data-vmw-conn]");
  if (ca) {
    const id = ca.getAttribute("data-id");
    const a = ca.getAttribute("data-vmw-conn");
    if (a === "edit") {
      const c = VMW_CONNS.find(x => x.id === id);
      vmwShowForm(c || null);
    } else if (a === "del") {
      await vmwDelete(id);
    } else if (a === "sync") {
      await vmwSync(id);
      await vmwLoadConnections();
      vmwShowConnections();
    }
  }
  if (e.target.id === "vmwConnBtn") { vmwShowConnections(); }
  if (e.target.id === "vmwSyncBtn") { await vmwSync(VMW_FILTER || null); }
});

document.addEventListener("submit", e => {
  if (e.target && e.target.id === "vmwForm") { e.preventDefault(); vmwSubmit(e.target); }
});

document.addEventListener("change", e => {
  if (e.target && e.target.id === "vmwConnSelect") {
    VMW_FILTER = e.target.value;
    vmwLoadInventories().then(vmwRenderPanel);
  }
});

/* 供 nav.js 的 _pageRenderers 调用（与 hyperv 同页，nav 里单独触发） */
if (typeof window._pageRenderers === "undefined") window._pageRenderers = {};
window._pageRenderers.vmware = loadVMwarePanel;
