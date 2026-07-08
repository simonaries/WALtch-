// WALtch monitoring dashboard — read-only.
// Polls /api/status and /api/backups at the configured base path.

(function () {
  "use strict";

  const basePath = (window.__WALTCH_BASE_PATH__ || "/").replace(/\/$/, "");
  const statusUrl = basePath + "/api/status";
  const backupsUrl = basePath + "/api/backups";

  const el = {
    generatedAt: document.getElementById("generatedAt"),
    storageType: document.getElementById("storageType"),
    encryptionBadge: document.getElementById("encryptionBadge"),
    totalBackups: document.getElementById("totalBackups"),
    totalInstances: document.getElementById("totalInstances"),
    totalSize: document.getElementById("totalSize"),
    statusBadge: document.getElementById("statusBadge"),
    lastUpdated: document.getElementById("lastUpdated"),
    instancesBody: document.getElementById("instancesBody"),
    backupsBody: document.getElementById("backupsBody"),
    instanceFilter: document.getElementById("instanceFilter"),
    onlyFull: document.getElementById("onlyFull"),
    refreshBtn: document.getElementById("refreshBtn"),
  };

  let lastStatus = null;
  let lastBackups = [];

  async function fetchJSON(url) {
    const res = await fetch(url, { headers: { Accept: "application/json" } });
    if (!res.ok) {
      throw new Error(url + " -> " + res.status);
    }
    return res.json();
  }

  function formatSize(bytes) {
    if (bytes === undefined || bytes === null) return "—";
    if (bytes < 1024) return bytes + " B";
    const units = ["KB", "MB", "GB", "TB", "PB"];
    let v = bytes / 1024;
    let i = 0;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return v.toFixed(1) + " " + units[i];
  }

  function formatTime(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return iso;
    return d.toLocaleString();
  }

  function escapeHtml(s) {
    if (s === undefined || s === null) return "";
    return String(s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function pill(cls, text) {
    return '<span class="pill ' + cls + '">' + escapeHtml(text) + '</span>';
  }

  function renderStatus(status) {
    lastStatus = status;
    el.storageType.textContent = status.storage_type || "—";
    el.encryptionBadge.textContent = "encryption: " + (status.encrypted ? "AES-256-GCM" : "off");
    el.totalBackups.textContent = status.total_backups ?? 0;
    el.totalInstances.textContent = (status.instances?.length || 0) + " instances";
    el.totalSize.textContent = formatSize(status.total_size_bytes || 0);
    el.generatedAt.textContent = "generated " + formatTime(status.generated_at);
    el.lastUpdated.textContent = "updated " + new Date().toLocaleTimeString();
    el.statusBadge.className = "card-value status-ok";
    el.statusBadge.textContent = "OK";

    const filter = el.instanceFilter.value.trim().toLowerCase();
    const rows = (status.instances || []).filter((i) => {
      if (!filter) return true;
      return i.name.toLowerCase().includes(filter) || i.type.toLowerCase().includes(filter);
    });

    if (rows.length === 0) {
      el.instancesBody.innerHTML = '<tr class="empty-row"><td colspan="7">No instances found.</td></tr>';
      return;
    }
    el.instancesBody.innerHTML = rows.map((i) => (
      "<tr>" +
      "<td><strong>" + escapeHtml(i.name) + "</strong></td>" +
      "<td>" + pill("pill-" + i.type, i.type) + "</td>" +
      "<td>" + i.full_backups + "</td>" +
      "<td>" + i.incrementals + "</td>" +
      "<td>" + formatSize(i.total_size_bytes) + "</td>" +
      "<td>" + escapeHtml(formatTime(i.last_backup_at)) + "</td>" +
      "<td><code>" + escapeHtml(i.last_backup_id || "—") + "</code></td>" +
      "</tr>"
    )).join("");
  }

  function renderBackups(backups) {
    lastBackups = backups || [];
    const onlyFull = el.onlyFull.checked;
    const filter = el.instanceFilter.value.trim().toLowerCase();
    const rows = lastBackups
      .filter((b) => !onlyFull || b.backup_type === "full")
      .filter((b) => {
        if (!filter) return true;
        return (b.instance_name || "").toLowerCase().includes(filter) ||
               (b.database_type || "").toLowerCase().includes(filter);
      })
      .slice()
      .sort((a, b) => new Date(b.start_time) - new Date(a.start_time))
      .slice(0, 100);

    if (rows.length === 0) {
      el.backupsBody.innerHTML = '<tr class="empty-row"><td colspan="8">No backups.</td></tr>';
      return;
    }
    el.backupsBody.innerHTML = rows.map((b) => {
      const kindPill = b.backup_type === "full" ? pill("pill-full", "full") : pill("pill-inc", "incremental");
      const typePill = pill("pill-" + b.database_type, b.database_type);
      const encPill = b.encrypted ? pill("pill-yes", "yes") : pill("pill-no", "no");
      return "<tr>" +
        "<td><strong>" + escapeHtml(b.instance_name) + "</strong></td>" +
        "<td>" + typePill + "</td>" +
        "<td>" + kindPill + "</td>" +
        "<td>" + escapeHtml(formatTime(b.start_time)) + "</td>" +
        "<td>" + escapeHtml(formatTime(b.end_time)) + "</td>" +
        "<td>" + formatSize(b.size) + "</td>" +
        "<td>" + encPill + "</td>" +
        "<td><code>" + escapeHtml(b.id) + "</code></td>" +
        "</tr>";
    }).join("");
  }

  function showError(message) {
    el.statusBadge.className = "card-value status-error";
    el.statusBadge.textContent = "ERROR";
    el.lastUpdated.textContent = escapeHtml(message);
  }

  async function refresh() {
    try {
      const [status, backups] = await Promise.all([fetchJSON(statusUrl), fetchJSON(backupsUrl)]);
      renderStatus(status);
      renderBackups(backups);
    } catch (err) {
      showError(err.message || String(err));
    }
  }

  el.refreshBtn.addEventListener("click", refresh);
  el.instanceFilter.addEventListener("input", () => {
    if (lastStatus) renderStatus(lastStatus);
    renderBackups(lastBackups);
  });
  el.onlyFull.addEventListener("change", () => renderBackups(lastBackups));

  refresh();
  setInterval(refresh, 15000);
})();
