/* sqlmcp UI — TablePlus-style shell: connection rail, Items/Queries/History sidebar,
   tabbed table browsers (Data / Structure / Index) and SQL query tabs. */

const FILTER_OPS = ["=", "!=", ">", ">=", "<", "<=", "contains", "not contains", "starts with", "ends with", "is null", "is not null", "in", "not in"];
const NO_VALUE_OPS = new Set(["is null", "is not null"]);
const LIMITS = [50, 100, 200, 500, 1000];
// Driver kinds: "sql" (sqlite/postgres/mysql/mssql), "kv" (redis), "search" (opensearch).
const DRIVERS = {
  sqlite:     { kind: "sql",    port: "",     host: "Host / SQLite path", hostPh: "/path/to.db", db: "Database", dsn: "optional full DSN", query: "SQL",  cm: "text/x-sqlite" },
  postgres:   { kind: "sql",    port: "5432", host: "Host", hostPh: "127.0.0.1", db: "Database", dsn: "postgres://user:pass@host:5432/db?sslmode=disable", query: "SQL", cm: "text/x-pgsql" },
  mysql:      { kind: "sql",    port: "3306", host: "Host", hostPh: "127.0.0.1", db: "Database", dsn: "user:pass@tcp(host:3306)/db?parseTime=true", query: "SQL", cm: "text/x-mysql" },
  mssql:      { kind: "sql",    port: "1433", host: "Host", hostPh: "127.0.0.1", db: "Database", dsn: "sqlserver://user:pass@host:1433?database=db", query: "SQL", cm: "text/x-mssql" },
  redis:      { kind: "kv",     port: "6379", host: "Host", hostPh: "127.0.0.1", db: "DB index (default 0)", dsn: "redis://user:pass@host:6379/0  (rediss:// for TLS)", query: "CMD", cm: null },
  opensearch: { kind: "search", port: "9200", host: "Host or URL", hostPh: "127.0.0.1 or https://search.example.com", db: null, dsn: "https://user:pass@host:9200?insecure=1", query: "REST", cm: { name: "javascript", json: true }, dashboards: true },
  obkv:       { kind: "obkv",   port: "2885", host: "ODP host (RPC)", hostPh: "127.0.0.1", db: "Database", user: "user@tenant#cluster", dsn: "odp://host:2885/db?sqlport=2883  or  http://config-server/services?...&obkv_sys_user=root&obkv_sys_password=…&sqlhost=…&sqlport=2881", query: "OBKV", cm: "text/x-mysql" },
};
const driverMeta = (d) => DRIVERS[d] || DRIVERS.postgres;
const kindOf = (d) => driverMeta(d).kind;
const activeKind = () => kindOf(state.active?.driver);
// Connection colors (Tailwind 500 shades). "" = no color.
const CONN_COLORS = [
  ["", "None"], ["#ef4444", "Red"], ["#f97316", "Orange"], ["#f59e0b", "Amber"], ["#22c55e", "Green"],
  ["#14b8a6", "Teal"], ["#3b82f6", "Blue"], ["#8b5cf6", "Violet"], ["#ec4899", "Pink"], ["#71717a", "Gray"],
];

const state = {
  connections: [],
  active: null,
  tables: [],
  columns: [], // from /schema: {schema, table, name, type}
  schemas: [],
  schema: null,
  sideTab: "items",
  search: "",
  collapsed: {}, // tree group -> collapsed
  tabs: [],
  activeTab: null,
  nextTab: 1,
  history: [],
  queries: [],
  hintTables: {},
  sidebarHidden: false,
  defaultLimit: 100,
  migrations: [],
  settings: {},
  chat: { open: false, threads: [], threadId: null, messages: [], streaming: false, abort: null, status: null },
};

const $ = (id) => document.getElementById(id);

// ---------- icons (Heroicons 2.x outline, MIT — https://heroicons.com) ----------

const ICONS = {
  "bars-3": "M3.75 6.75h16.5M3.75 12h16.5m-16.5 5.25h16.5",
  "bars-3-bottom-left": "M3.75 6.75h16.5M3.75 12h16.5m-16.5 5.25H12",
  "lock-closed": "M16.5 10.5V6.75a4.5 4.5 0 1 0-9 0v3.75m-.75 11.25h10.5a2.25 2.25 0 0 0 2.25-2.25v-6.75a2.25 2.25 0 0 0-2.25-2.25H6.75a2.25 2.25 0 0 0-2.25 2.25v6.75a2.25 2.25 0 0 0 2.25 2.25Z",
  "lock-open": "M13.5 10.5V6.75a4.5 4.5 0 1 1 9 0v3.75M3.75 21.75h10.5a2.25 2.25 0 0 0 2.25-2.25v-6.75a2.25 2.25 0 0 0-2.25-2.25H3.75a2.25 2.25 0 0 0-2.25 2.25v6.75a2.25 2.25 0 0 0 2.25 2.25Z",
  "arrow-path": "M16.023 9.348h4.992v-.001M2.985 19.644v-4.992m0 0h4.992m-4.993 0 3.181 3.183a8.25 8.25 0 0 0 13.803-3.7M4.031 9.865a8.25 8.25 0 0 1 13.803-3.7l3.181 3.182m0-4.991v4.99",
  "cog-6-tooth": "M9.594 3.94c.09-.542.56-.94 1.11-.94h2.593c.55 0 1.02.398 1.11.94l.213 1.281c.063.374.313.686.645.87.074.04.147.083.22.127.325.196.72.257 1.075.124l1.217-.456a1.125 1.125 0 0 1 1.37.49l1.296 2.247a1.125 1.125 0 0 1-.26 1.431l-1.003.827c-.293.241-.438.613-.43.992a7.723 7.723 0 0 1 0 .255c-.008.378.137.75.43.991l1.004.827c.424.35.534.955.26 1.43l-1.298 2.247a1.125 1.125 0 0 1-1.369.491l-1.217-.456c-.355-.133-.75-.072-1.076.124a6.47 6.47 0 0 1-.22.128c-.331.183-.581.495-.644.869l-.213 1.281c-.09.543-.56.94-1.11.94h-2.594c-.55 0-1.019-.398-1.11-.94l-.213-1.281c-.062-.374-.312-.686-.644-.87a6.52 6.52 0 0 1-.22-.127c-.325-.196-.72-.257-1.076-.124l-1.217.456a1.125 1.125 0 0 1-1.369-.49l-1.297-2.247a1.125 1.125 0 0 1 .26-1.431l1.004-.827c.292-.24.437-.613.43-.991a6.932 6.932 0 0 1 0-.255c.007-.38-.138-.751-.43-.992l-1.004-.827a1.125 1.125 0 0 1-.26-1.43l1.297-2.247a1.125 1.125 0 0 1 1.37-.491l1.216.456c.356.133.751.072 1.076-.124.072-.044.146-.086.22-.128.332-.183.582-.495.644-.869l.214-1.28Z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z",
  "table-cells": "M3.375 19.5h17.25m-17.25 0a1.125 1.125 0 0 1-1.125-1.125M3.375 19.5h7.5c.621 0 1.125-.504 1.125-1.125m-9.75 0V5.625m0 12.75v-1.5c0-.621.504-1.125 1.125-1.125m18.375 2.625V5.625m0 12.75c0 .621-.504 1.125-1.125 1.125m1.125-1.125v-1.5c0-.621-.504-1.125-1.125-1.125m0 3.75h-7.5A1.125 1.125 0 0 1 12 18.375m9.75-12.75c0-.621-.504-1.125-1.125-1.125H3.375c-.621 0-1.125.504-1.125 1.125m19.5 0v1.5c0 .621-.504 1.125-1.125 1.125M2.25 5.625v1.5c0 .621.504 1.125 1.125 1.125m0 0h17.25m-17.25 0h7.5c.621 0 1.125.504 1.125 1.125M3.375 8.25c-.621 0-1.125.504-1.125 1.125v1.5c0 .621.504 1.125 1.125 1.125m17.25-3.75h-7.5c-.621 0-1.125.504-1.125 1.125m8.625-1.125c.621 0 1.125.504 1.125 1.125v1.5c0 .621-.504 1.125-1.125 1.125m-17.25 0h7.5m-7.5 0c-.621 0-1.125.504-1.125 1.125v1.5c0 .621.504 1.125 1.125 1.125M12 10.875v-1.5m0 1.5c0 .621-.504 1.125-1.125 1.125M12 10.875c0 .621.504 1.125 1.125 1.125m-2.25 0c.621 0 1.125.504 1.125 1.125M13.125 12h7.5m-7.5 0c-.621 0-1.125.504-1.125 1.125M20.625 12c.621 0 1.125.504 1.125 1.125v1.5c0 .621-.504 1.125-1.125 1.125m-17.25 0h7.5M12 14.625v-1.5m0 1.5c0 .621-.504 1.125-1.125 1.125M12 14.625c0 .621.504 1.125 1.125 1.125m-2.25 0c.621 0 1.125.504 1.125 1.125m0 1.5v-1.5m0 0c0-.621.504-1.125 1.125-1.125m0 0h7.5",
  "eye": "M2.036 12.322a1.012 1.012 0 0 1 0-.639C3.423 7.51 7.36 4.5 12 4.5c4.638 0 8.573 3.007 9.963 7.178.07.207.07.431 0 .639C20.577 16.49 16.64 19.5 12 19.5c-4.638 0-8.573-3.007-9.963-7.178Z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z",
  "code-bracket": "M17.25 6.75 22.5 12l-5.25 5.25m-10.5 0L1.5 12l5.25-5.25m7.5-3-4.5 16.5",
  "pencil-square": "m16.862 4.487 1.687-1.688a1.875 1.875 0 1 1 2.652 2.652L10.582 16.07a4.5 4.5 0 0 1-1.897 1.13L6 18l.8-2.685a4.5 4.5 0 0 1 1.13-1.897l8.932-8.931Zm0 0L19.5 7.125M18 14v4.75A2.25 2.25 0 0 1 15.75 21H5.25A2.25 2.25 0 0 1 3 18.75V8.25A2.25 2.25 0 0 1 5.25 6H10",
  "x-mark": "M6 18 18 6M6 6l12 12",
  "chevron-right": "m8.25 4.5 7.5 7.5-7.5 7.5",
  "chevron-left": "M15.75 19.5 8.25 12l7.5-7.5",
  "chevron-down": "m19.5 8.25-7.5 7.5-7.5-7.5",
  "chevron-up": "m4.5 15.75 7.5-7.5 7.5 7.5",
  "plus": "M12 4.5v15m7.5-7.5h-15",
  "minus": "M5 12h14",
  "magnifying-glass": "m21 21-5.197-5.197m0 0A7.5 7.5 0 1 0 5.196 5.196a7.5 7.5 0 0 0 10.607 10.607Z",
  "funnel": "M12 3c2.755 0 5.455.232 8.083.678.533.09.917.556.917 1.096v1.044a2.25 2.25 0 0 1-.659 1.591l-5.432 5.432a2.25 2.25 0 0 0-.659 1.591v2.927a2.25 2.25 0 0 1-1.244 2.013L9.75 21v-6.568a2.25 2.25 0 0 0-.659-1.591L3.659 7.409A2.25 2.25 0 0 1 3 5.818V4.774c0-.54.384-1.006.917-1.096A48.32 48.32 0 0 1 12 3Z",
  "view-columns": "M9 4.5v15m6-15v15m-10.875 0h15.75c.621 0 1.125-.504 1.125-1.125V5.625c0-.621-.504-1.125-1.125-1.125H4.125C3.504 4.5 3 5.004 3 5.625v12.75c0 .621.504 1.125 1.125 1.125Z",
  "arrow-down-tray": "M3 16.5v2.25A2.25 2.25 0 0 0 5.25 21h13.5A2.25 2.25 0 0 0 21 18.75V16.5M16.5 12 12 16.5m0 0L7.5 12m4.5 4.5V3",
  "play": "M5.25 5.653c0-.856.917-1.398 1.667-.986l11.54 6.347a1.125 1.125 0 0 1 0 1.972l-11.54 6.347a1.125 1.125 0 0 1-1.667-.986V5.653Z",
  "bookmark": "M17.593 3.322c1.1.128 1.907 1.077 1.907 2.185V21L12 17.25 4.5 21V5.507c0-1.108.806-2.057 1.907-2.185a48.507 48.507 0 0 1 11.186 0Z",
  "circle-stack": "M20.25 6.375c0 2.278-3.694 4.125-8.25 4.125S3.75 8.653 3.75 6.375m16.5 0c0-2.278-3.694-4.125-8.25-4.125S3.75 4.097 3.75 6.375m16.5 0v11.25c0 2.278-3.694 4.125-8.25 4.125s-8.25-1.847-8.25-4.125V6.375m16.5 0v3.75m-16.5-3.75v3.75m16.5 0v3.75C20.25 15.903 16.556 17.75 12 17.75s-8.25-1.847-8.25-4.125v-3.75m16.5 0c0 2.278-3.694 4.125-8.25 4.125s-8.25-1.847-8.25-4.125",
  "trash": "m14.74 9-.346 9m-4.788 0L9.26 9m9.968-3.21c.342.052.682.107 1.022.166m-1.022-.165L18.16 19.673a2.25 2.25 0 0 1-2.244 2.077H8.084a2.25 2.25 0 0 1-2.244-2.077L4.772 5.79m14.456 0a48.108 48.108 0 0 0-3.478-.397m-12 .562c.34-.059.68-.114 1.022-.165m0 0a48.11 48.11 0 0 1 3.478-.397m7.5 0v-.916c0-1.18-.91-2.164-2.09-2.201a51.964 51.964 0 0 0-3.32 0c-1.18.037-2.09 1.022-2.09 2.201v.916m7.5 0a48.667 48.667 0 0 0-7.5 0",
  "clock": "M12 6v6h4.5m4.5 0a9 9 0 1 1-18 0 9 9 0 0 1 18 0Z",
  "check": "m4.5 12.75 6 6 9-13.5",
  "key": "M15.75 5.25a3 3 0 0 1 3 3m3 0a6 6 0 0 1-7.029 5.912c-.563-.097-1.159.026-1.563.43L10.5 17.25H8.25v2.25H6v2.25H2.25v-2.818c0-.597.237-1.17.659-1.591l6.499-6.499c.404-.404.527-1 .43-1.563A6 6 0 1 1 21.75 8.25Z",
  "arrow-top-right-on-square": "M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25",
  "sparkles": "M9.813 15.904 9 18.75l-.813-2.846a4.5 4.5 0 0 0-3.09-3.09L2.25 12l2.846-.813a4.5 4.5 0 0 0 3.09-3.09L9 5.25l.813 2.846a4.5 4.5 0 0 0 3.09 3.09L15.75 12l-2.846.813a4.5 4.5 0 0 0-3.09 3.09ZM18.259 8.715 18 9.75l-.259-1.035a3.375 3.375 0 0 0-2.455-2.456L14.25 6l1.036-.259a3.375 3.375 0 0 0 2.455-2.456L18 2.25l.259 1.035a3.375 3.375 0 0 0 2.456 2.456L21.75 6l-1.035.259a3.375 3.375 0 0 0-2.456 2.456Z",
  "paper-airplane": "M6 12 3.269 3.125A59.769 59.769 0 0 1 21.485 12 59.768 59.768 0 0 1 3.27 20.875L5.999 12Zm0 0h7.5",
  "arrow-up-on-square": "M9 8.25H7.5a2.25 2.25 0 0 0-2.25 2.25v9a2.25 2.25 0 0 0 2.25 2.25h9a2.25 2.25 0 0 0 2.25-2.25v-9a2.25 2.25 0 0 0-2.25-2.25H15m0-3-3-3m0 0-3 3m3-3V15",
  "wrench-screwdriver": "M11.42 15.17 17.25 21A2.652 2.652 0 0 0 21 17.25l-5.877-5.877M11.42 15.17l2.496-3.03c.317-.384.74-.626 1.208-.766M11.42 15.17l-4.655 5.653a2.548 2.548 0 1 1-3.586-3.586l6.837-5.63m5.108-.233c.55-.164 1.163-.188 1.743-.14a4.5 4.5 0 0 0 4.486-6.336l-3.276 3.277a3.004 3.004 0 0 1-2.25-2.25l3.276-3.276a4.5 4.5 0 0 0-6.336 4.486c.091 1.076-.071 2.264-.904 2.95l-.102.085m-1.745 1.437L5.909 7.5H4.5L2.25 3.75l1.5-1.5L7.5 4.5v1.409l4.26 4.26m-1.745 1.437 1.745-1.437m6.615 8.206L15.75 15.75M4.867 19.125h.008v.008h-.008v-.008Z",
  "information-circle": "m11.25 11.25.041-.02a.75.75 0 0 1 1.063.852l-.708 2.836a.75.75 0 0 0 1.063.853l.041-.021M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0Zm-9-3.75h.008v.008H12V8.25Z",
  "clipboard": "M15.666 3.888A2.25 2.25 0 0 0 13.5 2.25h-3c-1.03 0-1.9.693-2.166 1.638m7.332 0c.055.194.084.4.084.612v0a.75.75 0 0 1-.75.75H9.75a.75.75 0 0 1-.75-.75v0c0-.212.03-.418.084-.612m7.332 0c.646.049 1.288.11 1.927.184 1.1.128 1.907 1.077 1.907 2.185V19.5a2.25 2.25 0 0 1-2.25 2.25H6.75A2.25 2.25 0 0 1 4.5 19.5V6.257c0-1.108.806-2.057 1.907-2.185a48.208 48.208 0 0 1 1.927-.184",
};

function icon(name, cls = "w-4 h-4") {
  const d = ICONS[name];
  if (!d) return "";
  return `<svg class="ico ${cls}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${d.split(" M").map((seg, i) => `<path d="${i ? "M" + seg : seg}"/>`).join("")}</svg>`;
}

function hydrateIcons(root = document) {
  root.querySelectorAll("[data-icon]").forEach((el) => { el.innerHTML = icon(el.dataset.icon, el.dataset.iconCls || "w-4 h-4"); });
}

// ---------- helpers ----------

async function api(path, opts = {}) {
  const res = await fetch(path, { headers: { "Content-Type": "application/json", ...(opts.headers || {}) }, ...opts });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

function escapeHtml(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

function fmtCell(v) {
  if (v === null || v === undefined) return null;
  if (typeof v === "object") return JSON.stringify(v);
  return String(v);
}

function fmtTime(iso) {
  const d = new Date(iso);
  if (isNaN(d)) return "";
  const diff = (Date.now() - d) / 1000;
  if (diff < 60) return "just now";
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  return d.toLocaleDateString();
}

function lsGet(k, d) { try { const v = localStorage.getItem("sqlmcp." + k); return v === null ? d : JSON.parse(v); } catch { return d; } }
function lsSet(k, v) { try { localStorage.setItem("sqlmcp." + k, JSON.stringify(v)); } catch {} }

function isSimpleIdent(name) { return /^[A-Za-z_][A-Za-z0-9_]*$/.test(name || ""); }

function quoteIdent(name, driver) {
  if (!name) return "";
  if (isSimpleIdent(name)) return name;
  if (driver === "mysql" || driver === "obkv") return "`" + String(name).replaceAll("`", "``") + "`";
  if (driver === "mssql") return "[" + String(name).replaceAll("]", "]]") + "]";
  return '"' + String(name).replaceAll('"', '""') + '"';
}

function defaultSchemaFor(driver) {
  if (driver === "redis") return "db" + (String(state.active?.database || "").replace(/^db/i, "") || "0");
  if (driver === "opensearch") return "";
  return { postgres: "public", mssql: "dbo", sqlite: "main" }[driver] || state.active?.database || "";
}

function tableRef(schema, name, driver) {
  if (kindOf(driver) !== "sql" && kindOf(driver) !== "obkv") return name;
  const skip = !schema || schema === defaultSchemaFor(driver) || (driver === "mysql" && schema === state.active?.database);
  const t = quoteIdent(name, driver);
  return skip ? t : `${quoteIdent(schema, driver)}.${t}`;
}

function sqlLiteral(v) { return "'" + String(v).replaceAll("'", "''") + "'"; }
function f2glob(f, ns) {
  const prefix = ns === "(all keys)" || ns === "(no prefix)" ? "" : `${ns}:`;
  const v = f.value.replace(/([*?[\]\\])/g, "\\$1");
  return f.op === "starts with" ? `${prefix}${v}*` : `${prefix}*${v}*`;
}

function isView(t) { return /view|alias/i.test(t.type || ""); }

function tagChips(tags, cls = "") { return (tags || []).map((t) => `<span class="tag ${cls}">${escapeHtml(t)}</span>`).join(""); }
function connSearchText(c) { return [c.name, c.driver, ...(c.tags || [])].join(" "); }

// Sidebar grouping per item type; order is the display order.
const GROUP_ORDER = ["Tables", "Views", "Keyspace", "Key namespaces", "Indices", "Aliases"];
function groupOf(t) {
  const ty = String(t.type || "").toUpperCase();
  if (ty === "KEYSPACE") return "Keyspace";
  if (ty === "NAMESPACE") return "Key namespaces";
  if (ty === "INDEX") return "Indices";
  if (ty === "ALIAS") return "Aliases";
  return /VIEW/.test(ty) ? "Views" : "Tables";
}
function iconForItem(t) {
  const g = groupOf(t);
  if (g === "Keyspace") return ["circle-stack", "kv"];
  if (g === "Key namespaces") return ["key", "kv"];
  if (g === "Indices") return ["table-cells", "search"];
  if (g === "Aliases") return ["eye", "search"];
  return g === "Views" ? ["eye", "view"] : ["table-cells", "table"];
}

function popover(anchor, html, onMount) {
  closePopover();
  const el = document.createElement("div");
  el.id = "popover";
  el.className = "absolute z-50 rounded-lg border border-zinc-700 bg-ink-800 shadow-xl p-2 text-xs min-w-[10rem] max-h-72 overflow-auto";
  el.innerHTML = html;
  document.body.appendChild(el);
  const r = anchor.getBoundingClientRect();
  el.style.left = Math.max(8, Math.min(r.left, window.innerWidth - el.offsetWidth - 8)) + "px";
  el.style.top = (r.top - el.offsetHeight - 6 > 0 ? r.top - el.offsetHeight - 6 : r.bottom + 6) + "px";
  onMount?.(el);
  setTimeout(() => document.addEventListener("mousedown", popoverOutside), 0);
}
function popoverOutside(e) { if (!$("popover")?.contains(e.target)) closePopover(); }
function closePopover() { $("popover")?.remove(); document.removeEventListener("mousedown", popoverOutside); }

function download(filename, text, type) {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([text], { type }));
  a.download = filename;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

function toCSV(columns, rows) {
  const esc = (v) => { const s = v === null || v === undefined ? "" : fmtCell(v); return /[",\n]/.test(s) ? '"' + s.replaceAll('"', '""') + '"' : s; };
  return [columns.map(esc).join(","), ...rows.map((r) => columns.map((c) => esc(r[c])).join(","))].join("\n");
}

// ---------- connections ----------

async function loadConns() {
  state.connections = await api("/api/connections");
  renderRail();
}

function renderRail() {
  const item = (c) => `<button type="button" class="rail-btn ${state.active?.id === c.id ? "active" : ""} ${c.color ? "colored" : ""}" ${c.color ? `style="--conn-color:${escapeHtml(c.color)}"` : ""} data-id="${c.id}" title="${escapeHtml(c.name)} (${escapeHtml(c.driver)}${c.readOnly ? ", read-only" : ""})${c.tags?.length ? " · " + escapeHtml(c.tags.join(", ")) : ""}">${escapeHtml(c.name.slice(0, 2).toUpperCase())}</button>`;
  $("railConns").innerHTML = state.connections.map(item).join("");
  $("railConns").querySelectorAll("button").forEach((el) => (el.onclick = () => selectConn(el.dataset.id)));
  $("mobileConns").innerHTML = `<div class="px-2 pb-1 text-[11px] uppercase tracking-wider text-zinc-500">Connections</div>` +
    state.connections.map((c) => `<button type="button" class="tree-item ${state.active?.id === c.id ? "active" : ""}" data-id="${c.id}"><span class="inline-block w-2.5 h-2.5 rounded-full shrink-0" style="background:${escapeHtml(c.color || "transparent")};${c.color ? "" : "border:1px solid rgb(var(--zinc-600))"}"></span><span class="truncate">${escapeHtml(c.name)}</span><span class="flex gap-1 shrink-0">${tagChips(c.tags)}</span><span class="ml-auto text-zinc-500 text-[11px]">${escapeHtml(c.driver)}${c.readOnly ? " · RO" : ""}</span></button>`).join("") +
    `<button type="button" class="tree-item text-blue-400" id="mobileNewConn">${icon("plus")}<span>New connection</span></button>`;
  $("mobileConns").querySelectorAll("button[data-id]").forEach((el) => (el.onclick = () => { selectConn(el.dataset.id); closeSidebar(); }));
  $("mobileNewConn").onclick = () => openConnDialog();
}

async function selectConn(id) {
  const c = state.connections.find((x) => x.id === id);
  if (!c) return;
  if (state.active?.id !== id) {
    state.tabs.forEach((t) => t.panel?.remove());
    state.tabs = [];
    state.activeTab = null;
  }
  state.active = c;
  lsSet("lastConn", id);
  renderRail();
  renderConnPill();
  renderTabStrip();
  $("lockBtn").innerHTML = icon(c.readOnly ? "lock-closed" : "lock-open");
  $("newSqlLabel").textContent = driverMeta(c.driver).query;
  $("lockBtn").title = c.readOnly ? "Read-only connection (click to edit)" : "Writes allowed on this connection (click to edit)";
  try {
    const [tables, columns] = await Promise.all([
      api(`/api/connections/${id}/tables`),
      api(`/api/connections/${id}/schema`).catch(() => []),
    ]);
    state.tables = tables;
    state.columns = columns;
    state.schemas = [...new Set(tables.map((t) => t.schema || ""))].filter(Boolean).sort();
    const pref = defaultSchemaFor(c.driver);
    state.schema = state.schemas.includes(pref) ? pref : state.schemas[0] || "";
    buildHints();
    renderSchemaSelect();
    if (state.sideTab === "migrations") await loadMigrations();
    renderSidebar();
    renderConnPill();
    renderChatContext();
  } catch (err) {
    state.tables = [];
    state.columns = [];
    state.schemas = [];
    renderSchemaSelect();
    renderSidebar();
    $("sideItems").innerHTML = `<div class="px-2 py-3 text-rose-400 text-xs">${escapeHtml(err.message)}</div>`;
  }
}

function applyConnColor(c) {
  const pill = $("connPill"), stripe = $("connStripe");
  const color = c?.color || "";
  pill.classList.toggle("colored", !!color);
  pill.style.setProperty("--conn-color", color || "transparent");
  stripe.classList.toggle("hidden", !color);
  stripe.style.background = color;
}

function renderConnPill() {
  const c = state.active;
  applyConnColor(c);
  if (!c) { $("connPill").textContent = "No connection"; return; }
  const parts = [c.driver.toUpperCase(), c.name];
  if (c.database) parts.push(c.database);
  const tab = currentTab();
  if (tab?.type === "table") parts.push(`${tab.schema ? tab.schema + "." : ""}${tab.name}`);
  else if (tab?.type === "sql") parts.push(tab.title);
  $("connPill").innerHTML = `${escapeHtml(parts.join(" : "))}${c.tags?.length ? ` <span class="inline-flex gap-1 align-middle ml-1">${tagChips(c.tags)}</span>` : ""}${c.readOnly ? ' <span class="opacity-60">· read-only</span>' : ""}`;
}

function renderSchemaSelect() {
  const sel = $("schemaSelect");
  sel.innerHTML = state.schemas.map((s) => `<option value="${escapeHtml(s)}" ${s === state.schema ? "selected" : ""}>${escapeHtml(s)}</option>`).join("");
  sel.disabled = state.schemas.length <= 1;
  if (!state.schemas.length) sel.innerHTML = `<option>${escapeHtml(state.active?.database || "—")}</option>`;
}
$("schemaSelect").onchange = (e) => { state.schema = e.target.value; renderSidebar(); };

function buildHints() {
  const tables = {};
  for (const col of state.columns) {
    const full = tableRef(col.schema, col.table, state.active?.driver);
    const short = quoteIdent(col.table, state.active?.driver);
    (tables[full] ||= []).push(col.name);
    if (!(tables[short] ||= []).includes(col.name)) tables[short].push(col.name);
  }
  state.hintTables = tables;
  state.tabs.filter((t) => t.editor).forEach((t) => t.editor.setOption("hintOptions", { tables, completeSingle: false }));
}

// ---------- sidebar ----------

function renderSidebar() {
  document.querySelectorAll(".side-tab").forEach((b) => b.classList.toggle("active", b.dataset.tab === state.sideTab));
  document.querySelectorAll(".side-pane").forEach((p) => p.classList.add("hidden"));
  $("side" + state.sideTab[0].toUpperCase() + state.sideTab.slice(1)).classList.remove("hidden");
  $("sideSearch").placeholder = { items: "Search for item…", queries: "Search queries…", history: "Search history…", migrations: "Search migrations…" }[state.sideTab];
  if (state.sideTab === "items") renderItems();
  if (state.sideTab === "queries") renderQueries();
  if (state.sideTab === "history") renderHistory();
  if (state.sideTab === "migrations") renderMigrations();
}

document.querySelectorAll(".side-tab").forEach((b) => (b.onclick = async () => {
  state.sideTab = b.dataset.tab;
  if (state.sideTab === "history") await loadHistory();
  if (state.sideTab === "queries") await loadQueries();
  if (state.sideTab === "migrations") await loadMigrations();
  renderSidebar();
}));
$("sideSearch").addEventListener("input", (e) => { state.search = e.target.value; renderSidebar(); });
$("sideSearch").addEventListener("keydown", (e) => { if (e.key === "Escape") { e.target.value = ""; state.search = ""; renderSidebar(); } });

function matches(s) { return !state.search || String(s).toLowerCase().includes(state.search.trim().toLowerCase()); }

function renderItems() {
  const inSchema = state.tables.filter((t) => !state.schema || (t.schema || "") === state.schema);
  const present = new Set(inSchema.map(groupOf));
  const groups = GROUP_ORDER.filter((g) => present.has(g) || ((activeKind() === "sql" || activeKind() === "obkv") && (g === "Tables" || g === "Views")))
    .map((g) => ({ key: g, label: g, items: inSchema.filter((t) => groupOf(t) === g && matches(t.name)) }));
  if (!state.active) { $("sideItems").innerHTML = `<div class="px-2 py-3 text-zinc-500 text-xs">Pick a connection from the rail, or create one with +.</div>`; return; }
  $("sideItems").innerHTML = groups.map((g) => {
    const collapsed = !!state.collapsed[g.key] && !state.search;
    return `<div class="mt-1">
      <button type="button" class="group-hdr flex items-center gap-1 w-full px-1 py-1 text-xs text-zinc-400 hover:text-zinc-200" data-group="${g.key}">
        <span class="inline-flex transition-transform ${collapsed ? "" : "rotate-90"}">${icon("chevron-right", "w-3 h-3")}</span>
        <span>${g.label}</span><span class="text-zinc-600">(${g.items.length})</span>
      </button>
      <div class="${collapsed ? "hidden" : ""}">${g.items.map((t) => `
        <button type="button" class="tree-item ${isOpenTable(t) ? "active" : ""}" data-schema="${escapeHtml(t.schema || "")}" data-name="${escapeHtml(t.name)}" title="${escapeHtml(t.name)}">
          <span class="tree-icon ${iconForItem(t)[1]}">${icon(iconForItem(t)[0], "w-4 h-4")}</span>
          <span class="truncate">${escapeHtml(t.name)}</span>
        </button>`).join("") || `<div class="px-3 py-1 text-xs text-zinc-600">${state.search ? "No matches" : "None"}</div>`}
      </div>
    </div>`;
  }).join("");
  $("sideItems").querySelectorAll(".group-hdr").forEach((b) => (b.onclick = () => { state.collapsed[b.dataset.group] = !state.collapsed[b.dataset.group]; lsSet("collapsed", state.collapsed); renderItems(); }));
  $("sideItems").querySelectorAll(".tree-item").forEach((b) => (b.onclick = () => { openTable(b.dataset.schema, b.dataset.name); closeSidebar(); }));
}

function isOpenTable(t) { const tab = currentTab(); return tab?.type === "table" && tab.name === t.name && (tab.schema || "") === (t.schema || ""); }

async function loadHistory() { try { state.history = await api("/api/history"); } catch { state.history = []; } }
async function loadQueries() { try { state.queries = await api("/api/queries"); } catch { state.queries = []; } }

function renderHistory() {
  const items = state.history.filter((h) => matches(h.sql));
  $("sideHistory").innerHTML = items.length ? items.map((h) => `
    <button type="button" class="w-full text-left rounded-lg px-2 py-1.5 hover:bg-zinc-800/70 border-b border-zinc-800/60" data-id="${h.id}">
      <div class="font-mono text-[12px] text-zinc-200 truncate">${escapeHtml(h.sql.replace(/\s+/g, " ").slice(0, 120))}</div>
      <div class="text-[11px] text-zinc-500 flex gap-2 mt-0.5">
        <span class="${h.ok ? "text-emerald-500" : "text-rose-400"}">${h.ok ? "ok" : "error"}</span>
        <span>${h.rowCount} rows</span><span>${h.durationMs}ms</span><span>${escapeHtml(h.source)}</span><span class="ml-auto">${fmtTime(h.createdAt)}</span>
      </div>
    </button>`).join("") : `<div class="px-2 py-3 text-zinc-500 text-xs">No history yet.</div>`;
  $("sideHistory").querySelectorAll("button").forEach((b) => (b.onclick = () => {
    const h = state.history.find((x) => String(x.id) === b.dataset.id);
    if (h) { openSqlTab({ sql: h.sql }); closeSidebar(); }
  }));
}

function renderQueries() {
  const items = state.queries.filter((q) => matches(q.name) || matches(q.sql));
  $("sideQueries").innerHTML = items.length ? items.map((q) => `
    <div class="flex items-center gap-1 rounded-lg hover:bg-zinc-800/70 border-b border-zinc-800/60">
      <button type="button" class="flex-1 min-w-0 text-left px-2 py-1.5" data-id="${q.id}">
        <div class="text-zinc-200 truncate">${escapeHtml(q.name)}</div>
        <div class="font-mono text-[11px] text-zinc-500 truncate">${escapeHtml(q.sql.replace(/\s+/g, " ").slice(0, 100))}</div>
      </button>
      <button type="button" class="del-q tb-btn icon text-zinc-500 hover:text-rose-400" data-id="${q.id}" title="Delete">${icon("trash")}</button>
    </div>`).join("") : `<div class="px-2 py-3 text-zinc-500 text-xs">No saved queries. Use <b>Save</b> in a SQL tab.</div>`;
  $("sideQueries").querySelectorAll("button[data-id]:not(.del-q)").forEach((b) => (b.onclick = () => {
    const q = state.queries.find((x) => String(x.id) === b.dataset.id);
    if (q) { openSqlTab({ sql: q.sql, title: q.name, savedId: q.id }); closeSidebar(); }
  }));
  $("sideQueries").querySelectorAll(".del-q").forEach((b) => (b.onclick = async () => {
    if (b.dataset.armed !== "1") { b.dataset.armed = "1"; b.textContent = "Delete?"; b.classList.add("text-rose-400"); setTimeout(() => { b.dataset.armed = ""; b.innerHTML = icon("trash"); }, 2500); return; }
    await api(`/api/queries/${b.dataset.id}`, { method: "DELETE" });
    await loadQueries();
    renderQueries();
  }));
}

// ---------- tabs ----------

function currentTab() { return state.tabs.find((t) => t.id === state.activeTab) || null; }

function renderTabStrip() {
  $("tabStrip").innerHTML = state.tabs.map((t) => `
    <div class="tab-chip flex items-center gap-1 pl-3 pr-1 border-r border-zinc-800 cursor-pointer text-xs whitespace-nowrap ${t.id === state.activeTab ? "bg-ink-950 text-zinc-100" : "text-zinc-400 hover:text-zinc-200"}" data-id="${t.id}">
      <span class="${t.type === "sql" ? "text-blue-400" : "text-zinc-500"}">${icon(t.type === "sql" ? "code-bracket" : "table-cells", "w-3.5 h-3.5")}</span>
      <span class="max-w-[14rem] truncate">${escapeHtml(t.type === "table" ? t.name : t.title)}</span>
      <button type="button" class="close-tab ml-1 w-5 h-5 grid place-items-center rounded hover:bg-zinc-700 text-zinc-500 hover:text-zinc-100" title="Close">${icon("x-mark", "w-3 h-3")}</button>
    </div>`).join("");
  $("tabStrip").querySelectorAll(".tab-chip").forEach((el) => {
    el.onclick = (e) => { if (e.target.closest(".close-tab")) closeTab(Number(el.dataset.id)); else activateTab(Number(el.dataset.id)); };
    el.onauxclick = (e) => { if (e.button === 1) closeTab(Number(el.dataset.id)); };
  });
  $("emptyState").classList.toggle("hidden", state.tabs.length > 0);
}

function activateTab(id) {
  state.activeTab = id;
  state.tabs.forEach((t) => t.panel?.classList.toggle("hidden", t.id !== id));
  renderTabStrip();
  renderConnPill();
  if (state.sideTab === "items") renderItems();
  const tab = currentTab();
  if (tab?.editor) setTimeout(() => { tab.editor.refresh(); tab.editor.focus(); }, 0);
}

function closeTab(id) {
  const i = state.tabs.findIndex((t) => t.id === id);
  if (i < 0) return;
  state.tabs[i].panel?.remove();
  state.tabs.splice(i, 1);
  if (state.activeTab === id) {
    const next = state.tabs[Math.min(i, state.tabs.length - 1)];
    state.activeTab = next ? next.id : null;
  }
  activateTab(state.activeTab);
}

function newPanel() {
  const p = document.createElement("div");
  p.className = "absolute inset-0 flex flex-col min-h-0 hidden";
  $("tabBody").appendChild(p);
  return p;
}

// ---------- table browser tab ----------

function openTable(schema, name) {
  let tab = state.tabs.find((t) => t.type === "table" && t.name === name && (t.schema || "") === (schema || ""));
  if (!tab) {
    tab = {
      id: state.nextTab++, type: "table", schema: schema || "", name,
      view: "data", filters: [], showFilters: false, orderBy: null, desc: false,
      limit: state.defaultLimit, offset: 0, result: null, cols: null, indexes: null, hidden: new Set(),
      selected: null, loading: false, error: null, showDetail: true, fieldSearch: "", panel: newPanel(),
    };
    state.tabs.push(tab);
    buildTablePanel(tab);
    loadStructure(tab).then(() => loadRows(tab));
  }
  activateTab(tab.id);
}

function buildTablePanel(tab) {
  tab.panel.innerHTML = `
    <div class="tp-filters border-b border-zinc-800 bg-ink-900 px-2 py-1.5 space-y-1 hidden"></div>
    <div class="flex-1 min-h-0 flex relative">
      <div class="tp-content flex-1 min-w-0 min-h-0 overflow-auto"></div>
      ${detailAsideHtml()}
    </div>
    <div class="tp-bottom h-9 shrink-0 border-t border-zinc-800 bg-ink-900 flex items-center gap-2 px-2 text-xs">
      <div class="seg">
        <button type="button" data-view="data" class="active">Data</button>
        <button type="button" data-view="structure">Structure</button>
        <button type="button" data-view="index">Index</button>
      </div>
      <span class="tp-status text-zinc-400 truncate"></span>
      <div class="ml-auto flex items-center gap-1">
        <button type="button" class="tb-btn tp-filter-btn">${icon("funnel", "w-3.5 h-3.5")}Filters</button>
        <button type="button" class="tb-btn tp-columns-btn">${icon("view-columns", "w-3.5 h-3.5")}Columns</button>
        <button type="button" class="tb-btn tp-export-btn">${icon("arrow-down-tray", "w-3.5 h-3.5")}Export</button>
        <button type="button" class="tb-btn tp-sql-btn" title="Open as query">${icon("code-bracket", "w-3.5 h-3.5")}${driverMeta(state.active?.driver).query}</button>
        ${activeKind() === "search" ? `<button type="button" class="tb-btn icon tp-dash-btn" title="Open this query in OpenSearch Dashboards">${icon("arrow-top-right-on-square")}</button>` : ""}
        <button type="button" class="tb-btn icon tp-detail-btn" title="Toggle record detail panel">${icon("information-circle")}</button>
        <select class="tb-input tp-limit">${LIMITS.map((l) => `<option value="${l}" ${l === tab.limit ? "selected" : ""}>${l}</option>`).join("")}</select>
        <button type="button" class="tb-btn icon tp-prev" title="Previous page">${icon("chevron-left")}</button>
        <button type="button" class="tb-btn icon tp-next" title="Next page">${icon("chevron-right")}</button>
      </div>
    </div>`;
  const q = (s) => tab.panel.querySelector(s);
  if (activeKind() === "kv") q('.seg button[data-view="index"]').classList.add("hidden");
  q(".seg").querySelectorAll("button").forEach((b) => (b.onclick = () => setView(tab, b.dataset.view)));
  q(".tp-filter-btn").onclick = () => { tab.showFilters = !tab.showFilters; if (tab.showFilters && !tab.filters.length) tab.filters.push(newFilter(tab)); renderFilters(tab); };
  q(".tp-columns-btn").onclick = (e) => columnsPopover(tab, e.currentTarget);
  q(".tp-export-btn").onclick = (e) => exportPopover(tab, e.currentTarget);
  q(".tp-sql-btn").onclick = () => openSqlTab({ sql: browseSql(tab) });
  if (q(".tp-dash-btn")) q(".tp-dash-btn").onclick = (e) => openInDashboards(browseSql(tab), state.active, e.currentTarget);
  wireDetail(tab);
  q(".tp-limit").onchange = (e) => { tab.limit = Number(e.target.value); tab.offset = 0; loadRows(tab); };
  q(".tp-prev").onclick = () => { tab.offset = Math.max(0, tab.offset - tab.limit); loadRows(tab); };
  q(".tp-next").onclick = () => { tab.offset += tab.limit; loadRows(tab); };
}

function newFilter(tab) { return { on: true, column: tab.cols?.[0]?.name || "", op: "contains", value: "" }; }

function renderFilters(tab) {
  const box = tab.panel.querySelector(".tp-filters");
  box.classList.toggle("hidden", !tab.showFilters);
  tab.panel.querySelector(".tp-filter-btn").classList.toggle("!bg-blue-600", tab.filters.some((f) => f.on));
  tab.panel.querySelector(".tp-filter-btn").classList.toggle("!text-white", tab.filters.some((f) => f.on));
  if (!tab.showFilters) return;
  const cols = tab.cols || [];
  box.innerHTML = tab.filters.map((f, i) => `
    <div class="flex items-center gap-1.5" data-i="${i}">
      <input type="checkbox" class="f-on rounded border-zinc-700" ${f.on ? "checked" : ""} />
      <select class="tb-input f-col w-40">${cols.map((c) => `<option value="${escapeHtml(c.name)}" ${c.name === f.column ? "selected" : ""}>${escapeHtml(c.name)}</option>`).join("")}</select>
      <select class="tb-input f-op w-32">${FILTER_OPS.map((o) => `<option ${o === f.op ? "selected" : ""}>${o}</option>`).join("")}</select>
      <input class="tb-input f-val flex-1 min-w-0 font-mono" value="${escapeHtml(f.value)}" placeholder="${NO_VALUE_OPS.has(f.op) ? "" : f.op.includes("in") && !f.op.includes("contains") ? "a, b, c" : "value"}" ${NO_VALUE_OPS.has(f.op) ? "disabled" : ""} />
      <button type="button" class="tb-btn f-apply">Apply</button>
      <button type="button" class="tb-btn icon f-del" title="Remove">${icon("minus")}</button>
      <button type="button" class="tb-btn icon f-add" title="Add filter">${icon("plus")}</button>
    </div>`).join("") + `
    <div class="flex items-center gap-1.5 pt-0.5">
      <span class="text-[11px] text-zinc-500 hidden sm:inline">Enter to apply · uncheck to disable a rule</span>
      <div class="ml-auto flex gap-1">
        <button type="button" class="tb-btn f-clear">Clear</button>
        <button type="button" class="tb-btn f-apply-all !bg-blue-600 !text-white !border-blue-600">Apply All</button>
      </div>
    </div>`;
  const apply = () => { tab.offset = 0; loadRows(tab); };
  box.querySelectorAll("[data-i]").forEach((row) => {
    const f = tab.filters[Number(row.dataset.i)];
    row.querySelector(".f-on").onchange = (e) => { f.on = e.target.checked; apply(); };
    row.querySelector(".f-col").onchange = (e) => { f.column = e.target.value; };
    row.querySelector(".f-op").onchange = (e) => { f.op = e.target.value; renderFilters(tab); if (NO_VALUE_OPS.has(f.op)) apply(); };
    row.querySelector(".f-val").oninput = (e) => { f.value = e.target.value; };
    row.querySelector(".f-val").onkeydown = (e) => { if (e.key === "Enter") apply(); };
    row.querySelector(".f-apply").onclick = apply;
    row.querySelector(".f-del").onclick = () => { tab.filters.splice(Number(row.dataset.i), 1); if (!tab.filters.length) tab.showFilters = false; renderFilters(tab); apply(); };
    row.querySelector(".f-add").onclick = () => { tab.filters.splice(Number(row.dataset.i) + 1, 0, newFilter(tab)); renderFilters(tab); box.querySelectorAll(".f-val")[Number(row.dataset.i) + 1]?.focus(); };
  });
  box.querySelector(".f-clear").onclick = () => { tab.filters = []; tab.showFilters = false; renderFilters(tab); apply(); };
  box.querySelector(".f-apply-all").onclick = apply;
}

function activeFilters(tab) {
  return tab.filters.filter((f) => f.on && f.column && (NO_VALUE_OPS.has(f.op) || f.value !== "")).map(({ column, op, value }) => ({ column, op, value }));
}

function browseSql(tab) {
  const d = state.active?.driver;
  const kind = kindOf(d);
  if (kind === "kv") {
    let match = tab.name === "(all keys)" || tab.name === "(no prefix)" ? "*" : `${tab.name}:*`;
    const kf = activeFilters(tab).find((f) => f.column === "key" && (f.op === "contains" || f.op === "starts with"));
    if (kf) match = f2glob(kf, tab.name);
    const tf = activeFilters(tab).find((f) => f.column === "type" && f.op === "=");
    return `SELECT ${String(tab.schema || "db0").replace(/^db/, "")}
SCAN 0 MATCH ${match} COUNT ${tab.limit}${tf ? ` TYPE ${tf.value}` : ""}`;
  }
  if (kind === "obkv") {
    const where = activeFilters(tab).map((f) => {
      const lit = (v) => (/^-?\d+(\.\d+)?$/.test(v) ? v : sqlLiteral(v));
      switch (f.op) {
        case "is null": return `${f.column} IS NULL`;
        case "is not null": return `${f.column} IS NOT NULL`;
        case "in": case "not in": return `${f.column} ${f.op.toUpperCase()} (${f.value.split(",").map((v) => lit(v.trim())).join(", ")})`;
        default: return `${f.column} ${f.op} ${lit(f.value)}`;
      }
    });
    return `SCAN ${tab.name}${where.length ? ` WHERE ${where.join(" AND ")}` : ""} LIMIT ${tab.limit} OFFSET ${tab.offset}${tab.desc ? " DESC" : ""}`;
  }
  if (kind === "search") {
    const filter = [], mustNot = [];
    for (const f of activeFilters(tab)) {
      const c = f.column, v = f.value;
      switch (f.op) {
        case "=": filter.push(c === "_id" ? { ids: { values: [v] } } : { match_phrase: { [c]: v } }); break;
        case "!=": mustNot.push(c === "_id" ? { ids: { values: [v] } } : { match_phrase: { [c]: v } }); break;
        case ">": case ">=": case "<": case "<=": filter.push({ range: { [c]: { [{ ">": "gt", ">=": "gte", "<": "lt", "<=": "lte" }[f.op]]: v } } }); break;
        case "contains": filter.push({ wildcard: { [c]: { value: `*${v}*`, case_insensitive: true } } }); break;
        case "not contains": mustNot.push({ wildcard: { [c]: { value: `*${v}*`, case_insensitive: true } } }); break;
        case "starts with": filter.push({ prefix: { [c]: { value: v, case_insensitive: true } } }); break;
        case "ends with": filter.push({ wildcard: { [c]: { value: `*${v}`, case_insensitive: true } } }); break;
        case "is null": mustNot.push({ exists: { field: c } }); break;
        case "is not null": filter.push({ exists: { field: c } }); break;
        case "in": filter.push({ terms: { [c]: v.split(",").map((x) => x.trim()).filter(Boolean) } }); break;
        case "not in": mustNot.push({ terms: { [c]: v.split(",").map((x) => x.trim()).filter(Boolean) } }); break;
      }
    }
    const body = { from: tab.offset, size: tab.limit, track_total_hits: true, query: filter.length || mustNot.length ? { bool: { ...(filter.length ? { filter } : {}), ...(mustNot.length ? { must_not: mustNot } : {}) } } : { match_all: {} } };
    if (tab.orderBy) body.sort = [{ [tab.orderBy]: { order: tab.desc ? "desc" : "asc" } }];
    return `POST /${tab.name}/_search
${JSON.stringify(body, null, 2)}`;
  }
  const where = activeFilters(tab).map((f) => {
    const c = quoteIdent(f.column, d);
    switch (f.op) {
      case "contains": return `${c} LIKE ${sqlLiteral("%" + f.value + "%")}`;
      case "not contains": return `${c} NOT LIKE ${sqlLiteral("%" + f.value + "%")}`;
      case "starts with": return `${c} LIKE ${sqlLiteral(f.value + "%")}`;
      case "ends with": return `${c} LIKE ${sqlLiteral("%" + f.value)}`;
      case "is null": return `${c} IS NULL`;
      case "is not null": return `${c} IS NOT NULL`;
      case "in": case "not in": return `${c} ${f.op.toUpperCase()} (${f.value.split(",").map((v) => sqlLiteral(v.trim())).join(", ")})`;
      default: return `${c} ${f.op === "!=" ? "<>" : f.op} ${sqlLiteral(f.value)}`;
    }
  });
  let sql = `SELECT *\nFROM ${tableRef(tab.schema, tab.name, d)}`;
  if (where.length) sql += `\nWHERE ${where.join("\n  AND ")}`;
  if (tab.orderBy) sql += `\nORDER BY ${quoteIdent(tab.orderBy, d)}${tab.desc ? " DESC" : ""}`;
  sql += d === "mssql" ? `\nORDER BY (SELECT NULL) OFFSET ${tab.offset} ROWS FETCH NEXT ${tab.limit} ROWS ONLY;` : `\nLIMIT ${tab.limit} OFFSET ${tab.offset};`;
  if (d === "mssql" && tab.orderBy) sql = sql.replace("\nORDER BY (SELECT NULL) OFFSET", " OFFSET");
  return sql;
}

async function loadStructure(tab) {
  try {
    tab.cols = await api(`/api/connections/${state.active.id}/tables/${encodeURIComponent(tab.name)}?schema=${encodeURIComponent(tab.schema)}`);
  } catch (err) { tab.cols = []; tab.error = err.message; }
  if (tab.view === "structure") renderTab(tab);
}

async function loadIndexes(tab) {
  try {
    tab.indexes = await api(`/api/connections/${state.active.id}/tables/${encodeURIComponent(tab.name)}/indexes?schema=${encodeURIComponent(tab.schema)}`);
  } catch (err) { tab.indexes = []; tab.error = err.message; }
  renderTab(tab);
}

async function loadRows(tab) {
  tab.loading = true; tab.error = null; tab.selected = null;
  renderTab(tab);
  try {
    tab.result = await api(`/api/connections/${state.active.id}/tables/${encodeURIComponent(tab.name)}/rows`, {
      method: "POST",
      body: JSON.stringify({ schema: tab.schema, filters: activeFilters(tab), orderBy: tab.orderBy || "", desc: tab.desc, limit: tab.limit, offset: tab.offset }),
    });
  } catch (err) { tab.error = err.message; }
  tab.loading = false;
  renderTab(tab);
  renderFilters(tab);
}

function setView(tab, view) {
  tab.view = view;
  tab.panel.querySelectorAll(".seg button").forEach((b) => b.classList.toggle("active", b.dataset.view === view));
  if (view === "index" && !tab.indexes) loadIndexes(tab);
  renderTab(tab);
}

function renderTab(tab) {
  if (tab.type === "sql") return renderSqlResult(tab);
  const content = tab.panel.querySelector(".tp-content");
  const status = tab.panel.querySelector(".tp-status");
  const dataOnly = tab.view === "data";
  [".tp-filter-btn", ".tp-columns-btn", ".tp-export-btn", ".tp-sql-btn", ".tp-limit", ".tp-prev", ".tp-next"].forEach((s) => tab.panel.querySelector(s).classList.toggle("hidden", !dataOnly));
  tab.panel.querySelector(".tp-filters").classList.toggle("hidden", !dataOnly || !tab.showFilters);

  if (tab.view === "structure") {
    status.textContent = `${tab.cols?.length ?? 0} columns`;
    content.innerHTML = tab.cols ? simpleTable(["#", "Column", "Type", "Nullable", "Key"], tab.cols.map((c, i) => [i + 1, c.name, c.type, c.nullable ? "NULL" : "NOT NULL", c.pk ? "PK" : ""])) : loadingHtml();
    return;
  }
  if (tab.view === "index") {
    status.textContent = tab.indexes ? `${tab.indexes.length} indexes` : "Loading…";
    content.innerHTML = tab.indexes ? (tab.indexes.length ? simpleTable(["#", "Name", "Columns", "Unique", "Primary"], tab.indexes.map((x, i) => [i + 1, x.name, x.columns, x.unique ? "yes" : "", x.primary ? "yes" : ""])) : `<div class="p-4 text-zinc-500">No indexes.</div>`) : loadingHtml();
    return;
  }
  // data
  if (tab.error) { status.textContent = "Error"; content.innerHTML = `<div class="p-4 text-rose-400 font-mono text-xs whitespace-pre-wrap">${escapeHtml(tab.error)}</div>`; return; }
  if (!tab.result) { status.textContent = "Loading…"; content.innerHTML = loadingHtml(); return; }
  const r = tab.result;
  const from = r.total === 0 ? 0 : r.offset + 1;
  const to = r.offset + r.rowCount;
  const unknownTotal = r.total < 0;
  status.innerHTML = (tab.selected !== null ? `<span class="text-zinc-200">Row ${r.offset + tab.selected + 1} selected</span> · ` : "") +
    `${from}–${to} of ${unknownTotal ? "?" : r.total.toLocaleString()} rows · ${r.durationMs}ms${tab.loading ? " · loading…" : ""}`;
  tab.panel.querySelector(".tp-prev").disabled = r.offset <= 0;
  tab.panel.querySelector(".tp-next").disabled = unknownTotal ? r.rowCount < r.limit : to >= r.total;
  const visible = r.columns.filter((c) => !tab.hidden.has(c));
  renderGrid(content, {
    columns: visible, rows: r.rows, offset: r.offset, selected: tab.selected,
    orderBy: tab.orderBy, desc: tab.desc,
    onSort: (c) => { if (tab.orderBy === c) { if (tab.desc) { tab.orderBy = null; tab.desc = false; } else tab.desc = true; } else { tab.orderBy = c; tab.desc = false; } tab.offset = 0; loadRows(tab); },
    onSelect: (i) => { tab.selected = tab.selected === i ? null : i; if (tab.selected !== null) tab.showDetail = true; renderTab(tab); },
  });
  renderDetail(tab);
}

// ---------- record detail panel ----------

function detailAsideHtml() {
  return `<aside class="tp-detail hidden absolute inset-y-0 right-0 z-20 w-[85vw] shadow-2xl md:static md:w-80 md:shadow-none shrink-0 border-l border-zinc-800 bg-ink-900 flex-col min-h-0">
    <div class="p-2 border-b border-zinc-800 flex items-center gap-1 relative">
      <span class="absolute left-4 top-1/2 -translate-y-1/2 text-zinc-500 pointer-events-none">${icon("magnifying-glass", "w-3.5 h-3.5")}</span>
      <input type="search" class="tb-input dt-search w-full !pl-7" placeholder="Search for field…" autocomplete="off" spellcheck="false" />
      <button type="button" class="tb-btn icon dt-close" title="Hide panel">${icon("x-mark")}</button>
    </div>
    <div class="dt-fields flex-1 min-h-0 overflow-auto p-3 space-y-3"></div>
    <div class="dt-foot px-3 py-1.5 border-t border-zinc-800 text-[11px] text-zinc-500 truncate"></div>
  </aside>`;
}

function wireDetail(tab) {
  const aside = tab.panel.querySelector(".tp-detail");
  aside.querySelector(".dt-search").addEventListener("input", (e) => { tab.fieldSearch = e.target.value; renderDetail(tab); });
  aside.querySelector(".dt-search").addEventListener("keydown", (e) => { if (e.key === "Escape") { e.target.value = ""; tab.fieldSearch = ""; renderDetail(tab); } });
  aside.querySelector(".dt-close").onclick = () => { tab.showDetail = false; tab.selected = null; rerender(tab); };
  tab.panel.querySelector(".tp-detail-btn").onclick = () => toggleDetail(tab);
}

function rerender(tab) { if (tab.type === "sql") renderSqlResult(tab); else renderTab(tab); }

// Toolbar toggle: hide the panel if shown; otherwise show it for the current (or first) row.
function toggleDetail(tab) {
  const rows = tab.result && !tab.result.mutating ? tab.result.rows : [];
  const visible = tab.showDetail !== false && tab.selected !== null;
  if (visible) { tab.showDetail = false; }
  else { tab.showDetail = true; if (tab.selected === null && rows.length) tab.selected = 0; }
  rerender(tab);
}

function renderDetail(tab) {
  const aside = tab.panel.querySelector(".tp-detail");
  if (!aside) return;
  const r = tab.result;
  const row = r && !r.mutating && tab.selected !== null ? r.rows[tab.selected] : null;
  const show = !!row && tab.showDetail !== false;
  aside.classList.toggle("hidden", !show);
  aside.classList.toggle("flex", show);
  tab.panel.querySelector(".tp-detail-btn")?.classList.toggle("!text-blue-400", show);
  tab.panel.querySelector(".tp-detail-btn")?.setAttribute("title", show ? "Hide record detail panel" : "Show record detail panel");
  if (!show) return;
  const types = Object.fromEntries((tab.cols || []).map((c) => [c.name, c]));
  const q = (tab.fieldSearch || "").trim().toLowerCase();
  const cols = r.columns.filter((c) => !q || c.toLowerCase().includes(q));
  aside.querySelector(".dt-fields").innerHTML = cols.map((c) => {
    const v = row[c];
    const s = v !== null && typeof v === "object" ? JSON.stringify(v, null, 2) : fmtCell(v);
    const t = types[c];
    const meta = t ? `${escapeHtml(t.type || "")}${t.pk ? " · PK" : ""}${t.nullable === false ? " · not null" : ""}` : "";
    return `<div class="dt-field" data-col="${escapeHtml(c)}">
      <div class="flex items-baseline justify-between gap-2 text-xs">
        <span class="text-zinc-300 truncate">${escapeHtml(c)}</span>
        <span class="text-zinc-500 truncate shrink-0">${meta}</span>
      </div>
      <button type="button" class="dt-val mt-1 w-full text-left tb-input font-mono text-[12px] whitespace-pre-wrap break-all max-h-40 overflow-auto ${s === null ? "italic text-zinc-500" : ""}" title="Click to copy">${s === null ? "NULL" : escapeHtml(s)}</button>
    </div>`;
  }).join("") || `<div class="text-xs text-zinc-500">No fields match.</div>`;
  aside.querySelector(".dt-foot").textContent = `Row ${(r.offset || 0) + tab.selected + 1}${r.total > 0 ? ` of ${r.total.toLocaleString()}` : ""} · ${cols.length}/${r.columns.length} fields · ↑↓ to move`;
  aside.querySelectorAll(".dt-val").forEach((b) => (b.onclick = async () => {
    const v = fmtCell(row[b.parentElement.dataset.col]);
    try { await navigator.clipboard.writeText(v ?? "NULL"); } catch {}
    const old = b.innerHTML;
    b.innerHTML = `<span class="text-emerald-500 not-italic">${icon("check", "w-3 h-3 inline")} copied</span>`;
    setTimeout(() => { b.innerHTML = old; }, 800);
  }));
}

function moveSelection(tab, delta) {
  const r = tab.result;
  if (!r || !r.rows.length) return;
  const cur = tab.selected === null ? -1 : tab.selected;
  tab.selected = Math.max(0, Math.min(r.rows.length - 1, cur + delta));
  if (tab.type === "sql") renderSqlResult(tab); else renderTab(tab);
  tab.panel.querySelector(`tbody tr[data-i="${tab.selected}"]`)?.scrollIntoView({ block: "nearest" });
}

function loadingHtml() { return `<div class="p-4 text-zinc-500 text-xs">Loading…</div>`; }

function simpleTable(headers, rows) {
  return `<table class="grid-table min-w-full"><thead><tr>${headers.map((h, i) => `<th class="${i === 0 ? "rownum" : ""}">${escapeHtml(h)}</th>`).join("")}</tr></thead>
    <tbody>${rows.map((r) => `<tr>${r.map((v, i) => `<td class="${i === 0 ? "rownum" : ""}">${escapeHtml(v ?? "")}</td>`).join("")}</tr>`).join("")}</tbody></table>`;
}

function renderGrid(container, { columns, rows, offset = 0, selected = null, orderBy, desc, onSort, onSelect }) {
  if (!columns.length) { container.innerHTML = `<div class="p-4 text-zinc-500 text-xs">No columns.</div>`; return; }
  const th = (c) => `<th class="${onSort ? "sortable" : ""}" data-col="${escapeHtml(c)}">${escapeHtml(c)}${orderBy === c ? `<span class="inline-flex align-middle text-blue-400 ml-1">${icon(desc ? "chevron-down" : "chevron-up", "w-3 h-3")}</span>` : ""}</th>`;
  const td = (v) => { const s = fmtCell(v); return s === null ? `<td class="null">NULL</td>` : `<td title="${escapeHtml(s.slice(0, 500))}">${escapeHtml(s)}</td>`; };
  container.innerHTML = `<table class="grid-table min-w-full"><thead><tr><th class="rownum"></th>${columns.map(th).join("")}</tr></thead>
    <tbody>${rows.map((r, i) => `<tr data-i="${i}" class="${selected === i ? "selected" : ""}"><td class="rownum">${offset + i + 1}</td>${columns.map((c) => td(r[c])).join("")}</tr>`).join("")}</tbody></table>` +
    (rows.length ? "" : `<div class="p-4 text-zinc-500 text-xs">No rows.</div>`);
  if (onSort) container.querySelectorAll("th.sortable").forEach((h) => (h.onclick = () => onSort(h.dataset.col)));
  if (onSelect) container.querySelectorAll("tbody tr").forEach((tr) => (tr.onclick = () => onSelect(Number(tr.dataset.i))));
}

function columnsPopover(tab, anchor) {
  const cols = tab.result?.columns || tab.cols?.map((c) => c.name) || [];
  popover(anchor, `<div class="flex items-center justify-between mb-1 px-1"><span class="text-zinc-400">Columns</span><button type="button" class="text-blue-400 cp-all">Show all</button></div>` +
    cols.map((c) => `<label class="flex items-center gap-2 px-1 py-0.5 rounded hover:bg-zinc-800 cursor-pointer"><input type="checkbox" data-col="${escapeHtml(c)}" ${tab.hidden.has(c) ? "" : "checked"} class="rounded border-zinc-700" /><span class="font-mono truncate">${escapeHtml(c)}</span></label>`).join(""),
    (el) => {
      el.querySelectorAll("input").forEach((i) => (i.onchange = () => { if (i.checked) tab.hidden.delete(i.dataset.col); else tab.hidden.add(i.dataset.col); renderTab(tab); }));
      el.querySelector(".cp-all").onclick = () => { tab.hidden.clear(); renderTab(tab); el.querySelectorAll("input").forEach((i) => (i.checked = true)); };
    });
}

function exportPopover(tab, anchor) {
  const r = tab.result;
  if (!r) return;
  const columns = r.columns.filter((c) => !tab.hidden.has(c));
  const base = tab.type === "table" ? tab.name : "query";
  popover(anchor, `<div class="text-zinc-400 px-1 mb-1">Export ${r.rows.length} rows</div>
    <button type="button" class="ex-csv w-full text-left px-2 py-1 rounded hover:bg-zinc-800">CSV</button>
    <button type="button" class="ex-json w-full text-left px-2 py-1 rounded hover:bg-zinc-800">JSON</button>
    <button type="button" class="ex-clip w-full text-left px-2 py-1 rounded hover:bg-zinc-800">Copy as TSV</button>`,
    (el) => {
      el.querySelector(".ex-csv").onclick = () => { download(`${base}.csv`, toCSV(columns, r.rows), "text/csv"); closePopover(); };
      el.querySelector(".ex-json").onclick = () => { download(`${base}.json`, JSON.stringify(r.rows.map((row) => Object.fromEntries(columns.map((c) => [c, row[c]]))), null, 2), "application/json"); closePopover(); };
      el.querySelector(".ex-clip").onclick = () => { navigator.clipboard?.writeText([columns.join("\t"), ...r.rows.map((row) => columns.map((c) => fmtCell(row[c]) ?? "").join("\t"))].join("\n")); closePopover(); };
    });
}

// ---------- SQL tab ----------

function openSqlTab({ sql = "", title, savedId } = {}) {
  if (!state.active) return;
  const tab = {
    id: state.nextTab++, type: "sql", title: title || `Query ${state.tabs.filter((t) => t.type === "sql").length + 1}`,
    savedId: savedId || null, result: null, error: null, running: false, hidden: new Set(), selected: null, showDetail: true, fieldSearch: "", panel: newPanel(),
  };
  state.tabs.push(tab);
  tab.panel.innerHTML = `
    <div class="h-9 shrink-0 border-b border-zinc-800 bg-ink-900 flex items-center gap-2 px-2 text-xs">
      <span class="text-zinc-400 truncate sq-title">${escapeHtml(tab.title)}</span>
      <div class="ml-auto flex items-center gap-2">
        <label class="flex items-center gap-1.5 text-zinc-400 ${state.active.readOnly ? "opacity-50" : ""}" title="${state.active.readOnly ? "Connection is read-only" : "Allow INSERT/UPDATE/DELETE/DDL for this run"}">
          <input type="checkbox" class="sq-write rounded border-zinc-700" ${state.active.readOnly ? "disabled" : ""} /> Allow writes
        </label>
        <button type="button" class="tb-btn sq-save">${icon("bookmark", "w-3.5 h-3.5")}Save</button>
        <button type="button" class="tb-btn sq-export">${icon("arrow-down-tray", "w-3.5 h-3.5")}Export</button>
        ${kindOf(state.active.driver) === "search" ? `<button type="button" class="tb-btn sq-dash" title="Open this request in OpenSearch Dashboards">${icon("arrow-top-right-on-square", "w-3.5 h-3.5")}Dashboards</button>` : ""}
        <button type="button" class="tb-btn icon tp-detail-btn" title="Show record detail panel">${icon("information-circle")}</button>
        <button type="button" class="inline-flex items-center gap-1 rounded-lg bg-blue-600 hover:bg-blue-500 text-white px-3 py-1 font-medium sq-run" title="⌘⏎">${icon("play", "w-3.5 h-3.5")}Run</button>
      </div>
    </div>
    <div class="editor-host h-[200px] md:h-[240px] shrink-0 border-b border-zinc-800"><textarea></textarea></div>
    <div class="sq-status px-3 py-1 text-xs text-zinc-500 border-b border-zinc-800/60">Ready · ⌘⏎ to run${kindOf(state.active.driver) === "sql" ? " · Ctrl-Space autocomplete" : kindOf(state.active.driver) === "obkv" ? " · GET/SCAN/COUNT/PUT/DELETE via OBKV, or SQL" : kindOf(state.active.driver) === "kv" ? " · one Redis command per line, lines starting with # are ignored" : " · REST (GET/POST/PUT/DELETE path + JSON) or SQL"}</div>
    <div class="flex-1 min-h-0 flex relative">
      <div class="sq-content flex-1 min-w-0 min-h-0 overflow-auto"></div>
      ${detailAsideHtml()}
    </div>`;
  const q = (s) => tab.panel.querySelector(s);
  const meta = driverMeta(state.active.driver);
  tab.editor = CodeMirror.fromTextArea(q("textarea"), {
    mode: meta.cm === null ? null : meta.cm,
    lineNumbers: true, lineWrapping: true,
    extraKeys: { "Ctrl-Space": "autocomplete", "Cmd-Enter": () => runSql(tab), "Ctrl-Enter": () => runSql(tab) },
    hintOptions: { tables: state.hintTables, completeSingle: false },
  });
  tab.editor.setSize("100%", "100%");
  tab.editor.setValue(sql);
  if (meta.kind === "sql" || meta.kind === "obkv") {
    tab.editor.on("inputRead", (cm, change) => {
      if (change.origin === "complete") return;
      const ch = change.text[0];
      if (ch && /[A-Za-z0-9_.]/.test(ch)) CodeMirror.commands.autocomplete(cm, null, { completeSingle: false });
    });
  }
  if (!sql && meta.kind === "kv") tab.editor.setValue("# One command per line, e.g.\n# HGETALL user:1\n# SCAN 0 MATCH user:* COUNT 100\n");
  if (!sql && meta.kind === "obkv") tab.editor.setValue("-- KV statements go through the OBKV table API, SQL goes through the OceanBase SQL port.\n-- GET users id=1\n-- SCAN users WHERE age > 30 LIMIT 20\n-- PUT users id=1 SET name='alice'\n-- SELECT * FROM users LIMIT 10\n");
  if (!sql && meta.kind === "search") tab.editor.setValue("GET /_cat/indices?v\n\n# or: POST /my-index/_search  { \"query\": { \"match_all\": {} } }\n# or SQL: SELECT * FROM my-index LIMIT 10");
  q(".sq-run").onclick = () => runSql(tab);
  q(".sq-save").onclick = () => saveQueryDialog(tab);
  q(".sq-export").onclick = (e) => exportPopover(tab, e.currentTarget);
  if (q(".sq-dash")) q(".sq-dash").onclick = (e) => openInDashboards(tab.editor.getSelection() || tab.editor.getValue(), state.active, e.currentTarget);
  wireDetail(tab);
  activateTab(tab.id);
  return tab;
}

async function runSql(tab) {
  const sel = tab.editor.getSelection();
  let sql = (sel || tab.editor.getValue()).trim();
  if (activeKind() === "search") sql = sql.split("\n").filter((l) => !/^\s*#/.test(l)).join("\n").trim();
  const status = tab.panel.querySelector(".sq-status");
  if (!sql) { status.textContent = "SQL is empty"; status.className = "sq-status px-3 py-1 text-xs text-rose-400 border-b border-zinc-800/60"; return; }
  status.textContent = "Running…"; status.className = "sq-status px-3 py-1 text-xs text-zinc-400 border-b border-zinc-800/60";
  try {
    tab.result = await api(`/api/connections/${state.active.id}/query`, {
      method: "POST",
      body: JSON.stringify({ sql, allowWrite: tab.panel.querySelector(".sq-write").checked, maxRows: state.defaultLimit * 5 }),
    });
    tab.error = null;
    const r = tab.result;
    status.textContent = (r.mutating ? `${r.rowsAffected || 0} rows affected` : `${r.rowCount} rows${r.rowCount >= state.defaultLimit * 5 ? " (truncated)" : ""}`) + ` · ${r.durationMs}ms${sel ? " · ran selection" : ""}`;
    status.className = "sq-status px-3 py-1 text-xs text-emerald-500 border-b border-zinc-800/60";
  } catch (err) {
    tab.error = err.message; tab.result = null;
    status.textContent = err.message;
    status.className = "sq-status px-3 py-1 text-xs text-rose-400 border-b border-zinc-800/60";
  }
  tab.selected = null;
  renderSqlResult(tab);
  if (state.sideTab === "history") { await loadHistory(); renderHistory(); }
  if (state.sideTab === "migrations" && tab.result?.mutating) { await loadMigrations(); renderMigrations(); }
}

function renderSqlResult(tab) {
  const content = tab.panel.querySelector(".sq-content");
  renderDetail(tab);
  if (tab.error) { content.innerHTML = `<div class="p-4 text-rose-400 font-mono text-xs whitespace-pre-wrap">${escapeHtml(tab.error)}</div>`; return; }
  if (!tab.result) { content.innerHTML = ""; return; }
  if (tab.result.mutating) { content.innerHTML = `<div class="p-4 text-zinc-400 text-xs">Statement completed.</div>`; return; }
  renderGrid(content, { columns: tab.result.columns, rows: tab.result.rows, selected: tab.selected, onSelect: (i) => { tab.selected = tab.selected === i ? null : i; if (tab.selected !== null) tab.showDetail = true; renderSqlResult(tab); } });
}

function saveQueryDialog(tab) {
  const form = $("saveQueryForm");
  form.name.value = tab.savedId ? tab.title : (tab.title.startsWith("Query ") ? "" : tab.title);
  form.onsubmit = async (e) => {
    e.preventDefault();
    try {
      const saved = await api("/api/queries", { method: "POST", body: JSON.stringify({ id: tab.savedId || 0, connectionId: state.active.id, name: form.name.value, sql: tab.editor.getValue() }) });
      tab.savedId = saved.id; tab.title = saved.name;
      tab.panel.querySelector(".sq-title").textContent = tab.title;
      renderTabStrip(); renderConnPill();
      $("saveQueryDialog").close();
      await loadQueries();
      if (state.sideTab === "queries") renderQueries();
    } catch (err) { alert(err.message); }
  };
  $("saveQueryDialog").showModal();
  form.name.focus();
}
$("cancelSaveQuery").onclick = () => $("saveQueryDialog").close();

// ---------- connection dialog ----------

function openConnDialog(c) {
  const form = $("connForm");
  form.reset();
  $("testResult").textContent = ""; $("testResult").className = "text-sm min-h-5";
  $("connDialogTitle").textContent = c ? `Edit ${c.name}` : "New connection";
  $("deleteConn").classList.toggle("hidden", !c);
  $("deleteConn").textContent = "Delete"; $("deleteConn").dataset.armed = "";
  renderSwatches(c?.color || "");
  if (c) {
    form.id.value = c.id; form.name.value = c.name; form.driver.value = c.driver; form.host.value = c.host || "";
    form.port.value = c.port || ""; form.user.value = c.user || ""; form.database.value = c.database || ""; form.dsn.value = c.dsn || "";
    form.readOnly.checked = !!c.readOnly;
    form.tags.value = (c.tags || []).join(", ");
    form.dashboardUrl.value = c.dashboardUrl || "";
  } else form.readOnly.checked = true;
  renderTagPreview();
  applyDriverForm();
  $("connDialog").showModal();
}

function applyDriverForm() {
  const form = $("connForm");
  const m = driverMeta(form.driver.value);
  $("lblHost").textContent = m.host;
  form.host.placeholder = m.hostPh;
  form.port.placeholder = m.port || "n/a";
  form.port.disabled = form.driver.value === "sqlite";
  $("dbField").classList.toggle("hidden", m.db === null);
  if (m.db) $("lblDb").textContent = m.db;
  $("dsnInput").placeholder = m.dsn;
  form.user.placeholder = m.user || "";
  $("dashField").classList.toggle("hidden", !m.dashboards);
}
$("connForm").driver.addEventListener("change", applyDriverForm);

function renderSwatches(selected) {
  $("colorSwatches").innerHTML = CONN_COLORS.map(([hex, label]) => `
    <label class="swatch ${hex ? "" : "none"}" style="${hex ? `background:${hex}` : ""}" title="${label}">
      <input type="radio" name="color" value="${hex}" class="sr-only" ${hex === selected ? "checked" : ""} />
      ${hex ? "" : icon("x-mark", "w-3 h-3")}
    </label>`).join("");
}

function connectionFromForm() {
  const fd = new FormData($("connForm"));
  return {
    id: fd.get("id") || "", name: fd.get("name"), driver: fd.get("driver"), host: fd.get("host"), port: Number(fd.get("port") || 0),
    user: fd.get("user"), password: fd.get("password"), database: fd.get("database"), dsn: fd.get("dsn"), readOnly: fd.has("readOnly"),
    color: fd.get("color") || "",
    tags: String(fd.get("tags") || "").split(",").map((t) => t.trim()).filter(Boolean),
    dashboardUrl: String(fd.get("dashboardUrl") || "").trim(),
  };
}

// ---------- OpenSearch Dashboards links ----------

// dashboardsBase returns the configured Dashboards URL, or a guess from the host:
// AWS managed domains serve Dashboards at <endpoint>/_dashboards, self-hosted at :5601.
function dashboardsBase(c) {
  if (!c || kindOf(c.driver) !== "search") return "";
  if (c.dashboardUrl) return c.dashboardUrl.replace(/\/+$/, "");
  let host = (c.host || "").trim();
  if (!host) return "";
  if (!/^https?:\/\//i.test(host)) host = (c.port === 443 ? "https://" : "http://") + host;
  let u;
  try { u = new URL(host); } catch { return ""; }
  if (/\.(es|aoss)\.amazonaws\.com$/i.test(u.hostname)) return `${u.protocol}//${u.host}/_dashboards`;
  if (!u.port && c.port && c.port !== 443 && c.port !== 80) u.port = String(c.port);
  if (u.port === "9200" || u.port === "9243") u.port = "5601";
  return `${u.protocol}//${u.host}`.replace(/\/+$/, "");
}

// A code block is an OpenSearch request when it starts with a REST verb + path.
const OS_REQUEST_RE = /^\s*(GET|POST|PUT|DELETE|HEAD|PATCH)\s+\/?[\w\-.*,:%{}$]+/i;
function isOpenSearchRequest(code) { return OS_REQUEST_RE.test(String(code || "")); }

// Park the request on this server (Dev Tools only preloads from an http(s) URL) and open it.
async function openInDashboards(code, conn, btn) {
  const base = dashboardsBase(conn);
  if (!base) { flashButton(btn, "Set Dashboards URL"); return; }
  let text = String(code).trim();
  if (!/^\s*(GET|POST|PUT|DELETE|HEAD|PATCH)\s/i.test(text)) text = "GET " + text;
  try {
    const { path } = await api("/api/snippets", { method: "POST", body: JSON.stringify({ text }) });
    const loadFrom = new URL(path, window.location.origin).toString();
    window.open(`${base}/app/dev_tools#/console?load_from=${encodeURIComponent(loadFrom)}`, "_blank", "noopener");
    flashButton(btn, "Opened");
  } catch (err) {
    flashButton(btn, "Failed");
    setChatNotice(`Could not build the Dashboards link: ${err.message}`);
  }
}

function renderTagPreview() {
  const tags = String($("connTags").value || "").split(",").map((t) => t.trim()).filter(Boolean);
  $("connTagPreview").innerHTML = tagChips(tags);
}
$("connTags").addEventListener("input", renderTagPreview);

$("newConn").onclick = () => openConnDialog();
$("editConn").onclick = () => state.active && openConnDialog(state.active);
$("lockBtn").onclick = () => state.active && openConnDialog(state.active);
$("cancelConn").onclick = () => $("connDialog").close();

$("testConn").onclick = async (e) => {
  e.preventDefault();
  const result = $("testResult");
  result.textContent = "Testing…"; result.className = "text-sm min-h-5 text-zinc-400";
  try {
    const c = connectionFromForm();
    // For an existing connection with a blank password, test the saved record so the stored password is used.
    if (c.id && !c.password) await api(`/api/connections/${c.id}/test`, { method: "POST" });
    else await api("/api/test-connection", { method: "POST", body: JSON.stringify(c) });
    result.textContent = "Connection OK"; result.className = "text-sm min-h-5 text-emerald-400";
  } catch (err) { result.textContent = err.message; result.className = "text-sm min-h-5 text-rose-400"; }
};

$("deleteConn").onclick = async () => {
  const b = $("deleteConn");
  if (b.dataset.armed !== "1") { b.dataset.armed = "1"; b.textContent = "Confirm delete"; return; }
  const id = $("connForm").id.value;
  await api(`/api/connections/${id}`, { method: "DELETE" });
  $("connDialog").close();
  if (state.active?.id === id) { state.active = null; state.tabs.forEach((t) => t.panel.remove()); state.tabs = []; state.activeTab = null; state.tables = []; state.schemas = []; renderTabStrip(); renderConnPill(); renderSchemaSelect(); renderSidebar(); }
  await loadConns();
};

$("connForm").addEventListener("submit", async (e) => {
  e.preventDefault();
  const result = $("testResult");
  $("saveConn").disabled = true;
  result.textContent = "Saving…"; result.className = "text-sm min-h-5 text-zinc-400";
  try {
    const saved = await api("/api/connections", { method: "POST", body: JSON.stringify(connectionFromForm()) });
    $("connDialog").close();
    await loadConns();
    state.active = null; // force reload of tables even when editing the active connection
    await selectConn(saved.id);
  } catch (err) { result.textContent = err.message; result.className = "text-sm min-h-5 text-rose-400"; }
  finally { $("saveConn").disabled = false; }
});

// ---------- header / layout ----------

function openSidebar() { $("sidebar").classList.remove("-translate-x-full"); $("sidebarOverlay").classList.remove("hidden"); }
function closeSidebar() { $("sidebar").classList.add("-translate-x-full"); $("sidebarOverlay").classList.add("hidden"); }
$("openSidebar").onclick = openSidebar;
$("closeSidebar").onclick = closeSidebar;
$("sidebarOverlay").onclick = closeSidebar;

function applySidebarHidden() {
  $("sidebar").classList.toggle("md:hidden", state.sidebarHidden);
  $("sidebar").classList.toggle("md:flex", !state.sidebarHidden);
  lsSet("sidebarHidden", state.sidebarHidden);
  state.tabs.forEach((t) => t.editor?.refresh());
}
$("toggleSidebar").onclick = () => { state.sidebarHidden = !state.sidebarHidden; applySidebarHidden(); };

// ---- generic edge-drag resizer (sidebar grows right, chat dock grows left) ----
function makeResizer({ handle, panel, key, min, max, def, grow }) {
  const apply = (w) => {
    w = Math.max(min, Math.min(max, Math.round(w)));
    panel.style.setProperty(`--${key}-w`, w + "px");
    return w;
  };
  let width = apply(lsGet(key + "Width", def));
  let startX = 0, startW = 0;
  const onMove = (e) => { width = apply(startW + (e.clientX - startX) * grow); };
  const onUp = () => {
    document.removeEventListener("pointermove", onMove);
    document.removeEventListener("pointerup", onUp);
    document.body.classList.remove("resizing");
    panel.classList.add("transition-transform");
    lsSet(key + "Width", width);
    state.tabs.forEach((t) => t.editor?.refresh());
  };
  handle.addEventListener("pointerdown", (e) => {
    if (window.innerWidth < 768) return;
    e.preventDefault();
    startX = e.clientX;
    startW = panel.getBoundingClientRect().width;
    panel.classList.remove("transition-transform"); // no width animation while dragging
    document.body.classList.add("resizing");
    document.addEventListener("pointermove", onMove);
    document.addEventListener("pointerup", onUp);
  });
  handle.addEventListener("dblclick", () => { width = apply(def); lsSet(key + "Width", def); state.tabs.forEach((t) => t.editor?.refresh()); });
}

makeResizer({ handle: $("chatResizer"), panel: $("chatDock"), key: "chat", min: 300, max: 900, def: 416, grow: -1 });

// ---- sidebar resize (desktop only) ----
const SIDEBAR_MIN = 200, SIDEBAR_MAX = 720, SIDEBAR_DEFAULT = 320;
function applySidebarWidth(w) {
  w = Math.max(SIDEBAR_MIN, Math.min(SIDEBAR_MAX, Math.round(w)));
  state.sidebarWidth = w;
  $("sidebar").style.setProperty("--sidebar-w", w + "px");
  return w;
}
(function initSidebarResize() {
  const handle = $("sidebarResizer");
  const sidebar = $("sidebar");
  applySidebarWidth(lsGet("sidebarWidth", SIDEBAR_DEFAULT));
  let startX = 0, startW = 0;
  const onMove = (e) => { applySidebarWidth(startW + (e.clientX - startX)); };
  const onUp = () => {
    document.removeEventListener("pointermove", onMove);
    document.removeEventListener("pointerup", onUp);
    document.body.classList.remove("resizing");
    sidebar.classList.add("transition-transform");
    lsSet("sidebarWidth", state.sidebarWidth);
    state.tabs.forEach((t) => t.editor?.refresh());
  };
  handle.addEventListener("pointerdown", (e) => {
    if (window.innerWidth < 768) return;
    e.preventDefault();
    startX = e.clientX;
    startW = sidebar.getBoundingClientRect().width;
    sidebar.classList.remove("transition-transform"); // no width animation while dragging
    document.body.classList.add("resizing");
    document.addEventListener("pointermove", onMove);
    document.addEventListener("pointerup", onUp);
  });
  handle.addEventListener("dblclick", () => { applySidebarWidth(SIDEBAR_DEFAULT); lsSet("sidebarWidth", SIDEBAR_DEFAULT); });
})();

$("newSqlTab").onclick = () => openSqlTab();
$("refreshBtn").onclick = async () => {
  if (!state.active) return;
  const tab = currentTab();
  const id = state.active.id;
  state.active = null;
  await selectConnKeepTabs(id);
  if (tab?.type === "table") { tab.indexes = null; loadStructure(tab).then(() => loadRows(tab)); }
};
async function selectConnKeepTabs(id) {
  const tabs = state.tabs, active = state.activeTab;
  state.tabs = []; // prevent selectConn from removing panels
  await selectConn(id);
  state.tabs = tabs; state.activeTab = active;
  renderTabStrip(); renderConnPill();
}

window.addEventListener("resize", () => { if (window.innerWidth >= 768) closeSidebar(); state.tabs.forEach((t) => t.editor?.refresh()); });
document.addEventListener("keydown", (e) => {
  const mod = e.metaKey || e.ctrlKey;
  const tab = currentTab();
  const inField = /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName) || document.activeElement?.closest(".CodeMirror");
  if (!mod && !inField && tab?.result && (e.key === "ArrowDown" || e.key === "ArrowUp")) { e.preventDefault(); moveSelection(tab, e.key === "ArrowDown" ? 1 : -1); return; }
  if (!mod && !inField && tab && e.key === "Escape" && tab.selected !== null) { tab.selected = null; if (tab.type === "sql") renderSqlResult(tab); else renderTab(tab); return; }
  if (mod && e.key.toLowerCase() === "e") { e.preventDefault(); openSqlTab(); }
  if (mod && e.key.toLowerCase() === "r" && !e.shiftKey) { e.preventDefault(); $("refreshBtn").click(); }
  if (mod && e.key.toLowerCase() === "f" && !e.shiftKey && currentTab()?.type === "table") { e.preventDefault(); currentTab().panel.querySelector(".tp-filter-btn").click(); setTimeout(() => currentTab().panel.querySelector(".f-val")?.focus(), 0); }
  if (mod && e.key.toLowerCase() === "p" && !e.shiftKey) { e.preventDefault(); $("sideSearch").focus(); }
  if (mod && e.key.toLowerCase() === "j") { e.preventDefault(); state.chat.open = !state.chat.open; applyChatOpen(); }
});

// ---------- migrations (Flyway-style DDL log) ----------

async function loadMigrations() {
  if (!state.active) { state.migrations = []; return; }
  try { state.migrations = await api(`/api/connections/${state.active.id}/migrations`); } catch { state.migrations = []; }
}

function flywayName(m) { return `V${String(m.version).padStart(3, "0")}__${m.description}.sql`; }

function renderMigrations() {
  const box = $("sideMigrations");
  if (!state.active) { box.innerHTML = `<div class="px-2 py-3 text-zinc-500 text-xs">Pick a connection first.</div>`; return; }
  const kind = activeKind();
  const sqlish = kind === "sql" || kind === "obkv";
  const items = state.migrations.filter((m) => matches(m.description) || matches(m.sql) || matches(flywayName(m)));
  const capture = state.settings["migrations.capture"] !== "0";
  box.innerHTML = `
    <div class="flex items-center gap-1 px-1 pb-2 sticky top-0 bg-ink-900 z-10">
      <button type="button" id="migAdd" class="tb-btn" title="Add a script by hand">${icon("plus", "w-3.5 h-3.5")}Add</button>
      <button type="button" id="migExport" class="tb-btn" ${state.migrations.length ? "" : "disabled"}>${icon("arrow-down-tray", "w-3.5 h-3.5")}Export</button>
      <button type="button" id="migApply" class="tb-btn" ${state.migrations.length ? "" : "disabled"} title="Replay on another connection">${icon("arrow-up-on-square", "w-3.5 h-3.5")}Apply to…</button>
      <span class="ml-auto text-[11px] text-zinc-500">${state.migrations.length}</span>
    </div>
    ${!sqlish ? `<div class="px-2 py-2 text-xs text-amber-400">DDL capture applies to SQL connections. ${escapeHtml(state.active.name)} is ${escapeHtml(state.active.driver)}; you can still add scripts by hand.</div>` : ""}
    ${sqlish && !capture ? `<div class="px-2 py-2 text-xs text-amber-400">Capture is turned off in Settings › General. New DDL will not be recorded.</div>` : ""}
    ${items.length ? items.map((m) => `
      <div class="mig-item group rounded-lg border-b border-zinc-800/60 hover:bg-zinc-800/60" data-id="${m.id}">
        <button type="button" class="mig-open w-full text-left px-2 py-1.5">
          <div class="flex items-center gap-2">
            <span class="font-mono text-[11px] px-1.5 rounded bg-zinc-800 text-zinc-300">V${String(m.version).padStart(3, "0")}</span>
            <span class="text-zinc-200 truncate">${escapeHtml(m.description)}</span>
          </div>
          <div class="font-mono text-[11px] text-zinc-500 truncate mt-0.5">${escapeHtml(m.sql.replace(/\s+/g, " ").slice(0, 110))}</div>
          <div class="text-[11px] text-zinc-500 flex gap-2 mt-0.5"><span>${escapeHtml(m.source)}</span><span>${escapeHtml(m.checksum)}</span><span class="ml-auto">${fmtTime(m.createdAt)}</span></div>
        </button>
        <div class="hidden group-hover:flex items-center gap-1 px-2 pb-1.5">
          <button type="button" class="mig-rename tb-btn !py-0.5 !px-2">Rename</button>
          <button type="button" class="mig-copy tb-btn !py-0.5 !px-2">Copy</button>
          <button type="button" class="mig-del tb-btn !py-0.5 !px-2 text-zinc-500 hover:text-rose-400">Delete</button>
        </div>
      </div>`).join("") : `<div class="px-2 py-3 text-zinc-500 text-xs">${state.migrations.length ? "No matches." : sqlish ? "No DDL captured yet. Run a CREATE / ALTER / DROP statement from a SQL tab (or let an agent do it over MCP) and it will appear here as V001, V002, …" : "Nothing yet."}</div>`}`;
  $("migAdd").onclick = openMigAdd;
  $("migExport").onclick = (e) => migExportPopover(e.currentTarget);
  $("migApply").onclick = openMigApply;
  box.querySelectorAll(".mig-item").forEach((el) => {
    const m = state.migrations.find((x) => String(x.id) === el.dataset.id);
    el.querySelector(".mig-open").onclick = () => { openSqlTab({ sql: `-- ${flywayName(m)}\n${m.sql}`, title: flywayName(m) }); closeSidebar(); };
    el.querySelector(".mig-copy").onclick = () => navigator.clipboard?.writeText(m.sql);
    el.querySelector(".mig-rename").onclick = async () => {
      const d = prompt("Description (letters, digits, underscores):", m.description);
      if (d === null) return;
      try { await api(`/api/migrations/${m.id}`, { method: "PUT", body: JSON.stringify({ description: d }) }); await loadMigrations(); renderMigrations(); } catch (err) { setChatNotice(err.message); }
    };
    el.querySelector(".mig-del").onclick = async (e) => {
      const b = e.currentTarget;
      if (b.dataset.armed !== "1") { b.dataset.armed = "1"; b.textContent = "Delete? (renumbers later versions)"; b.classList.add("text-rose-400"); setTimeout(() => { b.dataset.armed = ""; b.textContent = "Delete"; }, 3000); return; }
      await api(`/api/migrations/${m.id}`, { method: "DELETE" });
      await loadMigrations(); renderMigrations();
    };
  });
}

function migExportPopover(anchor) {
  const base = `/api/connections/${state.active.id}/migrations/export`;
  popover(anchor, `<div class="text-zinc-400 px-1 mb-1">Export ${state.migrations.length} scripts</div>
    <a class="block px-2 py-1 rounded hover:bg-zinc-800" href="${base}?format=flyway" download>Flyway folder (.zip of V001__….sql)</a>
    <a class="block px-2 py-1 rounded hover:bg-zinc-800" href="${base}?format=sql" download>Single SQL script</a>`, (el) => el.querySelectorAll("a").forEach((a) => (a.onclick = () => setTimeout(closePopover, 100))));
}

function openMigAdd() {
  const form = $("migAddForm");
  form.reset();
  form.onsubmit = async (e) => {
    e.preventDefault();
    try {
      await api(`/api/connections/${state.active.id}/migrations`, { method: "POST", body: JSON.stringify({ description: form.description.value, sql: form.sql.value }) });
      $("migAddDialog").close();
      await loadMigrations(); renderMigrations();
    } catch (err) { alert(err.message); }
  };
  $("migAddDialog").showModal();
}
$("migAddCancel").onclick = () => $("migAddDialog").close();

function openMigApply() {
  const targets = state.connections.filter((c) => c.id !== state.active.id && (kindOf(c.driver) === "sql" || kindOf(c.driver) === "obkv"));
  $("migTarget").innerHTML = targets.length ? targets.map((c) => `<option value="${c.id}">${escapeHtml(c.name)} · ${escapeHtml(c.driver)}${c.readOnly ? " · read-only" : ""}</option>`).join("") : `<option value="">No other SQL connections</option>`;
  const list = $("migApplyList");
  const render = (rows) => {
    list.innerHTML = `<table class="w-full"><thead><tr class="text-zinc-500 text-left"><th class="px-2 py-1 w-8"><input type="checkbox" id="migAll" checked class="rounded border-zinc-700"/></th><th class="px-2 py-1">Version</th><th class="px-2 py-1">Description</th><th class="px-2 py-1">Status</th></tr></thead><tbody>${
      state.migrations.map((m) => { const r = rows?.find((x) => x.id === m.id); const st = r?.status || ""; const cls = { applied: "text-emerald-500", skipped: "text-zinc-500", failed: "text-rose-400", pending: "text-amber-400" }[st] || "";
        return `<tr class="border-t border-zinc-800/60"><td class="px-2 py-1"><input type="checkbox" class="mig-sel rounded border-zinc-700" value="${m.id}" checked/></td><td class="px-2 py-1 font-mono">V${String(m.version).padStart(3, "0")}</td><td class="px-2 py-1 truncate max-w-[16rem]" title="${escapeHtml(m.sql)}">${escapeHtml(m.description)}</td><td class="px-2 py-1 ${cls}">${escapeHtml(st)}${r?.error ? `<div class="text-rose-400 font-mono text-[11px] whitespace-pre-wrap">${escapeHtml(r.error)}</div>` : ""}${r?.durationMs ? ` <span class="text-zinc-600">${r.durationMs}ms</span>` : ""}</td></tr>`; }).join("")
    }</tbody></table>`;
    $("migAll").onchange = (e) => list.querySelectorAll(".mig-sel").forEach((c) => (c.checked = e.target.checked));
  };
  render(null);
  const selected = () => [...list.querySelectorAll(".mig-sel:checked")].map((c) => Number(c.value));
  const call = async (dryRun) => {
    const target = $("migTarget").value;
    if (!target) return;
    $("migApplyNote").textContent = dryRun ? "Previewing…" : "Applying…";
    try {
      const res = await api(`/api/connections/${state.active.id}/migrations/apply`, { method: "POST", body: JSON.stringify({ targetConnectionId: target, ids: selected(), dryRun }) });
      render(res.results);
      const counts = res.results.reduce((a, r) => ((a[r.status] = (a[r.status] || 0) + 1), a), {});
      $("migApplyNote").textContent = (dryRun ? "Preview: " : res.ok ? "Done: " : "Stopped at first failure: ") + Object.entries(counts).map(([k, v]) => `${v} ${k}`).join(", ");
      $("migApplyRun").disabled = dryRun ? !res.results.some((r) => r.status === "pending") : true;
    } catch (err) { $("migApplyNote").textContent = err.message; $("migApplyRun").disabled = true; }
  };
  $("migApplyPreview").onclick = () => call(true);
  $("migApplyRun").onclick = () => call(false);
  $("migApplyRun").disabled = true;
  $("migApplyNote").textContent = "Pick a target and press Preview. Scripts already on the target (same checksum) are skipped; execution stops at the first failure.";
  $("migTarget").onchange = () => { $("migApplyRun").disabled = true; render(null); };
  $("migApplyDialog").showModal();
}
$("migApplyCancel").onclick = () => $("migApplyDialog").close();

// ---------- AI chat (Kiro CLI, restricted to the sqlmcp MCP tools) ----------

function setChatNotice(msg) {
  const el = $("chatNotice");
  el.textContent = msg || "";
  el.classList.toggle("hidden", !msg);
}

function renderChatContext() {
  const c = state.active;
  $("chatContext").innerHTML = c
    ? `Context: ${escapeHtml(c.name)} (${escapeHtml(c.driver)}${c.readOnly ? ", read-only" : ""}) ${tagChips(c.tags)}`
    : "No connection selected";
}

function applyChatOpen() {
  $("chatDock").classList.toggle("hidden", !state.chat.open);
  $("chatDock").classList.toggle("flex", state.chat.open);
  $("toggleChat").classList.toggle("!text-blue-400", state.chat.open);
  lsSet("chatOpen", state.chat.open);
  state.tabs.forEach((t) => t.editor?.refresh());
  if (state.chat.open) { ensureChatLoaded(); setTimeout(() => $("chatInput").focus(), 50); }
}
$("toggleChat").onclick = () => { state.chat.open = !state.chat.open; applyChatOpen(); };
$("chatClose").onclick = () => { state.chat.open = false; applyChatOpen(); };

async function ensureChatLoaded() {
  if (!state.chat.status) await refreshChatStatus();
  if (!state.chat.threads.length) await loadChatThreads();
  if (!state.chat.threadId && state.chat.threads.length) await selectThread(state.chat.threads[0].id);
  renderChatContext();
}

async function refreshChatStatus() {
  try {
    const r = await api("/api/chat/status");
    state.chat.status = r;
    const st = r.status;
    if (state.settings["chat.enabled"] === "0") setChatNotice("AI assistant is disabled in Settings › AI.");
    else if (!st.ready) setChatNotice(st.problem || "The AI assistant is not configured; check Settings › AI.");
    else if (r.tempBuild && (r.transport || "cli") === "cli") setChatNotice("This instance runs via go run: the agent's MCP server path is temporary. Build the binary (go build -o sqlmcp .) so Kiro can start it reliably.");
    else setChatNotice("");
  } catch (err) { setChatNotice(err.message); }
}

async function loadChatThreads() {
  try { state.chat.threads = await api("/api/chat/threads"); } catch { state.chat.threads = []; }
  $("chatThreads").innerHTML = state.chat.threads.map((t) => `<option value="${t.id}" ${t.id === state.chat.threadId ? "selected" : ""}>${escapeHtml(t.title)}</option>`).join("") || `<option value="">No conversations</option>`;
}
$("chatThreads").onchange = (e) => selectThread(Number(e.target.value));

async function selectThread(id) {
  state.chat.threadId = id || null;
  $("chatThreads").value = String(id || "");
  state.chat.messages = id ? await api(`/api/chat/threads/${id}/messages`).catch(() => []) : [];
  renderChatMessages();
}

$("chatNew").onclick = async () => {
  const t = await api("/api/chat/threads", { method: "POST", body: JSON.stringify({ connectionId: state.active?.id || "" }) });
  await loadChatThreads();
  await selectThread(t.id);
  $("chatInput").focus();
};
$("chatDelete").onclick = async (e) => {
  if (!state.chat.threadId) return;
  const b = e.currentTarget;
  if (b.dataset.armed !== "1") { b.dataset.armed = "1"; b.classList.add("!text-rose-400"); setTimeout(() => { b.dataset.armed = ""; b.classList.remove("!text-rose-400"); }, 2500); return; }
  await api(`/api/chat/threads/${state.chat.threadId}`, { method: "DELETE" });
  state.chat.threadId = null;
  await loadChatThreads();
  await selectThread(state.chat.threads[0]?.id || null);
};

// Minimal markdown: fences, inline code, bold, bullets, pipe tables, paragraphs.
// Models often glue a fence to the end of a sentence ("…run it fresh.```") or start the
// content on the fence line. Put fences back on their own lines before parsing.
function normalizeFences(md) {
  return String(md || "")
    .replace(/\r\n?/g, "\n")
    .replace(/([^\n`])(```)/g, "$1\n$2")
    // The lookahead stops the language token from backtracking ("```sql" must not split
    // into "```sq" + "l"); it only fires when real content is glued to the fence.
    .replace(/(```[A-Za-z0-9_+.-]*)(?![A-Za-z0-9_+.-])([^\n`])/g, "$1\n$2");
}

function renderMarkdown(md, ctx = {}) {
  const osConn = ctx.osConn || null;
  const out = [];
  const lines = normalizeFences(md).split("\n");
  let i = 0;
  const inline = (t) => escapeHtml(t).replace(/`([^`]+)`/g, "<code>$1</code>").replace(/\*\*([^*]+)\*\*/g, "<b>$1</b>");
  while (i < lines.length) {
    const l = lines[i];
    const fence = /^```\s*(\w+)?/.exec(l);
    if (fence) {
      const lang = (fence[1] || "").toLowerCase();
      const buf = [];
      i++;
      while (i < lines.length && !/^```/.test(lines[i])) buf.push(lines[i++]);
      i++;
      const code = buf.join("\n");
      const runnable = state.active && (lang === "sql" || lang === "" || lang === "redis" || lang === "json" || lang === "http");
      const osBtn = osConn && isOpenSearchRequest(code)
        ? `<button type="button" class="tb-btn !py-0 !px-1.5 code-dash" data-code="${escapeHtml(code)}" data-conn="${escapeHtml(osConn.id)}" title="Open this request in OpenSearch Dashboards Dev Tools (${escapeHtml(osConn.name)})">${icon("arrow-top-right-on-square", "w-3 h-3")}Dashboards</button>`
        : "";
      out.push(`<div class="relative code-block"><pre><code>${escapeHtml(code)}</code></pre><div class="absolute top-1 right-1 flex gap-1 opacity-70 hover:opacity-100"><button type="button" class="tb-btn !py-0 !px-1.5 code-copy" data-code="${escapeHtml(code)}">Copy</button>${runnable ? `<button type="button" class="tb-btn !py-0 !px-1.5 code-run" data-code="${escapeHtml(code)}">Open in tab</button>` : ""}${osBtn}</div></div>`);
      continue;
    }
    if (/^\s*\|.*\|\s*$/.test(l) && i + 1 < lines.length && /^\s*\|[\s:|-]+\|\s*$/.test(lines[i + 1])) {
      const cells = (row) => row.trim().replace(/^\||\|$/g, "").split("|").map((c) => inline(c.trim()));
      const head = cells(l);
      i += 2;
      const body = [];
      while (i < lines.length && /^\s*\|.*\|\s*$/.test(lines[i])) body.push(cells(lines[i++]));
      out.push(`<div class="overflow-x-auto"><table><thead><tr>${head.map((h) => `<th>${h}</th>`).join("")}</tr></thead><tbody>${body.map((r) => `<tr>${r.map((c) => `<td>${c}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`);
      continue;
    }
    if (/^\s*[-*]\s+/.test(l)) {
      const items = [];
      while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) items.push(inline(lines[i++].replace(/^\s*[-*]\s+/, "")));
      out.push(`<ul>${items.map((x) => `<li>${x}</li>`).join("")}</ul>`);
      continue;
    }
    if (/^\s*#{1,6}\s/.test(l)) { out.push(`<p><b>${inline(l.replace(/^\s*#{1,6}\s/, ""))}</b></p>`); i++; continue; }
    if (l.trim() === "") { i++; continue; }
    const para = [];
    while (i < lines.length && lines[i].trim() !== "" && !/^```/.test(lines[i]) && !/^\s*[-*]\s+/.test(lines[i]) && !/^\s*\|.*\|\s*$/.test(lines[i])) para.push(inline(lines[i++]));
    out.push(`<p>${para.join("<br>")}</p>`);
  }
  return out.join("");
}

function toolCardHtml(ev) {
  const name = String(ev.title || "tool").replace(/^sqlmcp___/, "").replace(/^@?sqlmcp\//, "");
  const input = ev.input ? (typeof ev.input === "string" ? ev.input : JSON.stringify(ev.input, null, 2)) : "";
  const output = ev.output === undefined || ev.output === null ? "" : typeof ev.output === "string" ? ev.output : JSON.stringify(ev.output, null, 2);
  const sql = ev.input && typeof ev.input === "object" ? ev.input.sql : "";
  const st = ev.status || "";
  const dot = { completed: "text-emerald-500", failed: "text-rose-400", error: "text-rose-400" }[st] || "text-amber-400";
  const running = st !== "completed" && st !== "failed" && st !== "error";
  return `<details class="tool-card ${running ? "running" : ""}" ${st === "failed" || st === "error" ? "open" : ""}>
    <summary><span class="${dot}">●</span><span class="font-mono text-zinc-300">${escapeHtml(name)}</span>${sql ? `<span class="font-mono text-zinc-500 truncate">${escapeHtml(String(sql).replace(/\s+/g, " ").slice(0, 60))}</span>` : ""}<span class="ml-auto text-zinc-500">${escapeHtml(st)}</span></summary>
    ${input ? `<pre><code>${escapeHtml(input.slice(0, 4000))}</code></pre>` : ""}${output ? `<pre><code>${escapeHtml(output.slice(0, 6000))}${output.length > 6000 ? "\n…" : ""}</code></pre>` : ""}
  </details>`;
}

// Merge tool_call + tool_result events by toolId so each tool shows once with its final status.
// The connection an assistant turn worked against: prefer the one its tool calls named,
// fall back to the active connection. Only OpenSearch connections get Dashboards links.
function osConnFor(events) {
  for (const e of [...(events || [])].reverse()) {
    const id = e?.input && typeof e.input === "object" ? e.input.connection_id : null;
    const c = id && state.connections.find((x) => x.id === id);
    if (c && kindOf(c.driver) === "search") return c;
  }
  return state.active && kindOf(state.active.driver) === "search" ? state.active : null;
}

function mergeToolEvents(events) {
  const byId = new Map();
  for (const e of events || []) {
    const cur = byId.get(e.toolId) || { title: e.title, toolId: e.toolId };
    byId.set(e.toolId, { ...cur, ...e, title: e.title || cur.title, input: e.input ?? cur.input, output: e.output ?? cur.output, status: e.status || cur.status });
  }
  return [...byId.values()];
}

function renderChatMessages() {
  const box = $("chatMessages");
  if (!state.chat.threadId) { box.innerHTML = `<div class="text-zinc-500 text-xs px-1">Start a conversation with <b>+</b>. The assistant can list tables, describe schema and run queries on your saved connections, nothing else.</div>`; return; }
  box.innerHTML = state.chat.messages.map((m) => {
    if (m.role === "user") return `<div class="chat-msg user"><div class="bubble whitespace-pre-wrap">${escapeHtml(m.content)}</div></div>`;
    let events = [];
    try { events = m.events ? JSON.parse(m.events) : []; } catch {}
    return `<div class="chat-msg assistant">${mergeToolEvents(events).map(toolCardHtml).join("")}<div class="bubble">${renderMarkdown(m.content, { osConn: osConnFor(events) })}</div></div>`;
  }).join("") || `<div class="text-zinc-500 text-xs px-1">Ask something like “which tables have a merchant_id column?” or “count rows per status in merchant”.</div>`;
  wireCodeButtons(box);
  box.scrollTop = box.scrollHeight;
}

// Clipboard with a fallback for browsers/origins where navigator.clipboard is unavailable
// (e.g. the app opened over a LAN address instead of localhost).
async function copyText(text) {
  try {
    if (navigator.clipboard?.writeText) { await navigator.clipboard.writeText(text); return true; }
  } catch {}
  try {
    const ta = document.createElement("textarea");
    ta.value = text; ta.setAttribute("readonly", ""); ta.style.position = "fixed"; ta.style.opacity = "0";
    document.body.appendChild(ta); ta.select();
    const ok = document.execCommand("copy");
    ta.remove();
    return ok;
  } catch { return false; }
}

function flashButton(b, text) {
  const old = b.textContent;
  b.textContent = text;
  b.disabled = true;
  setTimeout(() => { b.textContent = old; b.disabled = false; }, 1200);
}

// Code-block buttons are handled by delegation on the message list, so they work while a
// reply is still streaming and after re-renders without re-attaching handlers.
$("chatMessages").addEventListener("click", async (e) => {
  const copy = e.target.closest(".code-copy");
  if (copy) { e.preventDefault(); flashButton(copy, (await copyText(copy.dataset.code)) ? "Copied" : "Copy failed"); return; }
  const dash = e.target.closest(".code-dash");
  if (dash) {
    e.preventDefault();
    openInDashboards(dash.dataset.code, state.connections.find((c) => c.id === dash.dataset.conn) || state.active, dash);
    return;
  }
  const run = e.target.closest(".code-run");
  if (run) {
    e.preventDefault();
    if (!state.active) { flashButton(run, "Pick a connection first"); return; }
    const tab = openSqlTab({ sql: run.dataset.code });
    flashButton(run, "Opened");
    if (window.innerWidth < 768) { state.chat.open = false; applyChatOpen(); }
    setTimeout(() => tab?.editor?.focus(), 50);
  }
});

function wireCodeButtons() { /* handled by delegation above */ }

$("chatInput").addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); $("chatForm").requestSubmit(); } });
$("chatStop").onclick = () => state.chat.abort?.abort();

$("chatForm").addEventListener("submit", async (e) => {
  e.preventDefault();
  const text = $("chatInput").value.trim();
  if (!text || state.chat.streaming) return;
  if (!state.chat.threadId) { await $("chatNew").onclick(); }
  const tid = state.chat.threadId;
  $("chatInput").value = "";
  state.chat.messages.push({ role: "user", content: text });
  const live = { role: "assistant", content: "", events: "[]", _events: [] };
  state.chat.messages.push(live);
  renderChatMessages();
  const box = $("chatMessages");
  const liveEl = document.createElement("div");
  liveEl.className = "chat-msg assistant";
  liveEl.innerHTML = `<div class="chat-working"><span class="dots"><i></i><i></i><i></i></span><span class="label">Thinking…</span><span class="elapsed"></span></div><div class="tools"></div><div class="bubble cursor-blink"></div>`;
  box.lastElementChild?.remove(); // replace static placeholder for the live message
  box.appendChild(liveEl);
  const bubble = liveEl.querySelector(".bubble"), tools = liveEl.querySelector(".tools");
  const working = liveEl.querySelector(".chat-working");
  const label = working.querySelector(".label"), elapsed = working.querySelector(".elapsed");
  const started = Date.now();
  const ticker = setInterval(() => {
    const s = Math.round((Date.now() - started) / 1000);
    elapsed.textContent = s >= 60 ? `${Math.floor(s / 60)}m ${s % 60}s` : `${s}s`;
  }, 250);
  // Phase text follows the last thing the model did, so the wait is never silent.
  const phase = () => {
    if (live._waiting) return live._waiting;
    if (live._thought && !live.content) return live._thought.replace(/\s+/g, " ").slice(0, 70);
    const open = mergeToolEvents(live._events).filter((e) => e.status !== "completed" && e.status !== "failed" && e.status !== "error");
    if (open.length) return `Running ${String(open[open.length - 1].title || "tool").replace(/^sqlmcp___|^@?sqlmcp\//, "")}…`;
    if (live._events.length && !live.content) return "Reading results…";
    if (live.content) return "Writing answer…";
    return "Thinking…";
  };
  const paint = () => {
    label.textContent = phase();
    bubble.innerHTML = renderMarkdown(live.content, { osConn: osConnFor(live._events) }) || `<div class="space-y-1.5 py-0.5"><div class="skeleton w-3/4"></div><div class="skeleton w-1/2"></div></div>`;
    tools.innerHTML = mergeToolEvents(live._events).map(toolCardHtml).join("");
    box.scrollTop = box.scrollHeight;
  };
  paint();
  state.chat.streaming = true;
  $("chatSendBtn").disabled = true; $("chatStop").classList.remove("hidden");
  $("chatSendBtn").innerHTML = `<span class="dots inline-flex gap-[3px]"><i class="w-[5px] h-[5px] rounded-full bg-white/80"></i></span>Working`;
  const ctrl = new AbortController(); state.chat.abort = ctrl;
  let errorText = "";
  try {
    const res = await fetch(`/api/chat/threads/${tid}/send`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ message: text, connectionId: state.active?.id || "" }), signal: ctrl.signal });
    if (!res.ok) {
      const d = await res.json().catch(() => ({}));
      if (res.status === 409) $("chatInput").value = text; // keep the message so it can be resent
      throw new Error(d.error || res.statusText);
    }
    const reader = res.body.getReader(); const dec = new TextDecoder(); let buf = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      let idx;
      while ((idx = buf.indexOf("\n\n")) >= 0) {
        const chunk = buf.slice(0, idx); buf = buf.slice(idx + 2);
        const line = chunk.split("\n").find((l) => l.startsWith("data: "));
        if (!line) continue;
        let ev; try { ev = JSON.parse(line.slice(6)); } catch { continue; }
        if (ev.type === "text") { live.content += ev.text; live._waiting = null; }
        else if (ev.type === "thought") { live._thought = ev.text; live._waiting = null; }
        else if (ev.type === "tool_call" || ev.type === "tool_result") { live._events.push(ev); live._waiting = null; }
        else if (ev.type === "error") errorText = ev.text;
        else if (ev.type === "log") {
          live._logs = live._logs || [];
          live._logs.push(ev.text);
          // The server warns when the CLI has gone quiet; show it instead of burying it.
          if (/^still waiting/i.test(ev.text)) live._waiting = ev.text;
        }
        paint();
      }
    }
  } catch (err) {
    if (err.name !== "AbortError") errorText = err.message; else errorText = live.content ? "" : "Stopped.";
  } finally {
    state.chat.streaming = false; state.chat.abort = null;
    clearInterval(ticker);
    working.remove();
    $("chatSendBtn").disabled = false; $("chatStop").classList.add("hidden");
    $("chatSendBtn").innerHTML = `${icon("paper-airplane", "w-3.5 h-3.5")}Send`;
    bubble.classList.remove("cursor-blink");
  }
  if (errorText) { live.content = (live.content ? live.content + "\n\n" : "") + "⚠️ " + errorText; }
  else if (!live.content && !live._events.length) { live.content = "⚠️ The assistant returned no answer." + (live._logs?.length ? "\n\n```\n" + live._logs.slice(-6).join("\n") + "\n```" : ""); }
  live.events = JSON.stringify(live._events);
  paint();
  wireCodeButtons(liveEl);
  await loadChatThreads();
  // Re-read the thread so the panel matches what was stored: a stopped or failed turn is
  // now persisted too, instead of vanishing on the next reload.
  if (state.chat.threadId === tid) {
    try { state.chat.messages = await api(`/api/chat/threads/${tid}/messages`); renderChatMessages(); } catch {}
  }
  if (/^\s*(create|alter|drop|truncate)/i.test(text) || live._events.some((e) => /execute_sql/.test(e.title || ""))) { if (state.sideTab === "migrations") { await loadMigrations(); renderMigrations(); } if (state.sideTab === "history") { await loadHistory(); renderHistory(); } }
});

// ---------- server-side settings ----------

async function loadSettings() {
  try { state.settings = await api("/api/settings"); } catch { state.settings = {}; }
}
async function saveSettings(patch) {
  state.settings = await api("/api/settings", { method: "PUT", body: JSON.stringify(patch) });
}

// One entry per transport. Everything the AI settings pane needs to know about a transport
// lives here, so adding another one is a row plus a radio in index.html.
const TRANSPORTS = {
  cli: { label: "Kiro CLI", note: "Each message starts kiro-cli, which boots its agent server first; expect ~30s before the first word." },
  direct: { label: "Kiro direct", note: "Direct mode uses a private API under your own Kiro subscription. Personal use; it is not enabled by default." },
  openai: {
    label: "OpenAI",
    note: "Works with any endpoint that speaks the OpenAI chat-completions API.",
    keys: { base: "chat.openaiBaseUrl", model: "chat.openaiModel", key: "chat.openaiApiKey" },
    defaults: { base: "https://api.openai.com/v1", model: "gpt-4o" },
    keyPlaceholder: "sk-…",
  },
  anthropic: {
    label: "Anthropic",
    note: "Works with any endpoint that speaks the Anthropic messages API.",
    keys: { base: "chat.anthropicBaseUrl", model: "chat.anthropicModel", key: "chat.anthropicApiKey" },
    defaults: { base: "https://api.anthropic.com", model: "claude-sonnet-4-5" },
    keyPlaceholder: "sk-ant-…",
  },
};
function currentTransport() {
  const t = state.settings["chat.transport"] || "cli";
  return TRANSPORTS[t] ? t : "cli";
}

async function renderAiSettings() {
  await loadSettings();
  $("aiEnabled").checked = state.settings["chat.enabled"] !== "0";
  const transport = currentTransport();
  const spec = TRANSPORTS[transport];
  $("aiTransport").querySelectorAll("input[name=transport]").forEach((el) => (el.checked = el.value === transport));
  $("aiTransportNote").textContent = spec.note;
  $("aiKiroSettings").classList.toggle("hidden", !!spec.keys);
  $("aiProviderSettings").classList.toggle("hidden", !spec.keys);
  $("aiBinary").value = state.settings["chat.kiroBinary"] || "";
  $("aiModel").value = state.settings["chat.kiroModel"] || "";
  $("aiApiKey").value = "";
  $("aiApiKeyState").textContent = state.settings["chat.kiroApiKeySet"] ? "A key is saved. Enter a new one to replace it." : "No key saved.";
  if (spec.keys) {
    $("aiProviderName").textContent = spec.label;
    $("aiProviderBaseUrl").value = state.settings[spec.keys.base] || "";
    $("aiProviderBaseUrl").placeholder = spec.defaults.base;
    $("aiProviderModel").value = state.settings[spec.keys.model] || "";
    $("aiProviderModel").placeholder = spec.defaults.model;
    $("aiProviderKey").value = "";
    $("aiProviderKey").placeholder = spec.keyPlaceholder;
    $("aiProviderKeyState").textContent = state.settings[spec.keys.key + "Set"] ? "A key is saved. Enter a new one to replace it." : "No key saved.";
  }
  $("aiStatus").innerHTML = `<span class="text-zinc-500">Checking ${escapeHtml(spec.label)}…</span>`;
  try {
    const r = await api("/api/chat/status");
    state.chat.status = r;
    const st = r.status;
    $("aiAgentPath").textContent = st.agentPath || "";
    const what = transport === "cli" ? escapeHtml(st.version || (st.found ? "kiro-cli found" : "kiro-cli not found")) : escapeHtml(st.identity || spec.label);
    $("aiStatus").innerHTML = `
      <div class="flex items-start gap-2"><span class="${st.ready ? "text-emerald-500" : "text-amber-400"}">${icon(st.ready ? "check" : "information-circle", "w-4 h-4")}</span>
      <div class="space-y-0.5 min-w-0">
        <div class="text-zinc-200">${st.ready ? "Ready" : "Not ready"} · ${what}</div>
        ${transport === "cli" ? `<div>Auth: ${st.loggedIn ? `logged in${st.identity ? ` (${escapeHtml(st.identity)})` : ""}` : st.hasApiKey ? "API key" : "none"}${st.hasApiKey && st.loggedIn ? " + API key" : ""}</div>` : `<div>Auth: ${st.hasApiKey ? "API key" : "none (local endpoint)"}</div>`}
        <div class="font-mono truncate">${escapeHtml(st.binary)}</div>
        ${st.problem ? `<div class="text-amber-400">${escapeHtml(st.problem)}</div>` : ""}
        ${r.tempBuild && transport === "cli" ? `<div class="text-amber-400">Running via go run: build a stable binary (go build -o sqlmcp .) so the agent's MCP server path survives restarts.</div>` : ""}
      </div></div>`;
  } catch (err) { $("aiStatus").innerHTML = `<span class="text-rose-400">${escapeHtml(err.message)}</span>`; }
}
async function saveAiSetting(patch) {
  await saveSettings(patch);
  state.chat.status = null;
  await renderAiSettings();
  refreshChatStatus();
}
$("aiTransport").addEventListener("change", (e) => {
  if (e.target.name !== "transport") return;
  saveAiSetting({ "chat.transport": e.target.value });
});
$("aiEnabled").onchange = async (e) => { await saveSettings({ "chat.enabled": e.target.checked ? "1" : "0" }); refreshChatStatus(); };
$("aiBinary").onchange = async (e) => { await saveSettings({ "chat.kiroBinary": e.target.value }); renderAiSettings(); };
$("aiModel").onchange = async (e) => { await saveSettings({ "chat.kiroModel": e.target.value }); };
$("aiApiKeySave").onclick = async () => {
  const v = $("aiApiKey").value.trim();
  if (!v) return;
  await saveAiSetting({ "chat.kiroApiKey": v });
};
$("aiApiKeyClear").onclick = () => saveAiSetting({ "chat.kiroApiKey": "" });
$("aiWriteAgent").onclick = async () => { await api("/api/chat/status?writeAgent=1"); renderAiSettings(); };
// Provider fields write to whichever provider is selected, so both keep their own settings.
const providerKeys = () => TRANSPORTS[currentTransport()].keys;
$("aiProviderBaseUrl").onchange = (e) => saveAiSetting({ [providerKeys().base]: e.target.value });
$("aiProviderModel").onchange = (e) => saveAiSetting({ [providerKeys().model]: e.target.value });
$("aiProviderKeySave").onclick = () => {
  const v = $("aiProviderKey").value.trim();
  if (v) saveAiSetting({ [providerKeys().key]: v });
};
$("aiProviderKeyClear").onclick = () => saveAiSetting({ [providerKeys().key]: "" });
$("setCapture").onchange = async (e) => { await saveSettings({ "migrations.capture": e.target.checked ? "1" : "0" }); if (state.sideTab === "migrations") renderMigrations(); };

// ---------- settings / theme ----------

function showSettingsTab(tab) {
  document.querySelectorAll(".set-tab").forEach((b) => b.classList.toggle("active", b.dataset.tab === tab));
  $("setGeneral").classList.toggle("hidden", tab !== "general");
  $("setMcp").classList.toggle("hidden", tab !== "mcp");
  $("setAi").classList.toggle("hidden", tab !== "ai");
  if (tab === "mcp") renderMcpSettings();
  if (tab === "ai") renderAiSettings();
  if (tab === "general") loadSettings().then(() => { $("setCapture").checked = state.settings["migrations.capture"] !== "0"; });
}
document.querySelectorAll(".set-tab").forEach((b) => (b.onclick = () => showSettingsTab(b.dataset.tab)));

function openSettings(tab = "general") {
  renderThemeOptions();
  $("defaultLimit").value = String(state.defaultLimit);
  showSettingsTab(tab);
  $("settingsDialog").showModal();
}
$("openSettings").onclick = () => openSettings();
$("closeSettings").onclick = () => $("settingsDialog").close();

// ---------- MCP settings ----------

function shellQuote(s) { return /^[A-Za-z0-9_\/.:-]+$/.test(s) ? s : "'" + s.replaceAll("'", "'\\''") + "'"; }

function codeBlock(title, code, lang = "") {
  return `<div class="rounded-lg border border-zinc-800 overflow-hidden">
    <div class="flex items-center justify-between px-3 py-1.5 bg-ink-900 border-b border-zinc-800 text-xs">
      <span class="text-zinc-300">${escapeHtml(title)}</span>
      <button type="button" class="tb-btn copy-btn" data-copy="${escapeHtml(code)}">${icon("clipboard", "w-3.5 h-3.5")}Copy</button>
    </div>
    <pre class="px-3 py-2 text-[12px] font-mono text-zinc-200 overflow-x-auto whitespace-pre" data-lang="${lang}">${escapeHtml(code)}</pre>
  </div>`;
}

async function renderMcpSettings() {
  const box = $("setMcp");
  let info;
  try { info = await api("/api/mcp"); } catch (err) { box.innerHTML = `<div class="text-rose-400 text-sm">${escapeHtml(err.message)}</div>`; return; }

  await loadSettings();
  const args = ["--mcp"];
  if (info.customDataDir) args.push("-data", info.dataDir);
  const cmdLine = [shellQuote(info.executable), ...args.map(shellQuote)].join(" ");
  const json = JSON.stringify({ mcpServers: { sqlmcp: { command: info.executable, args } } }, null, 2);
  const yaml = `mcp_servers:\n  sqlmcp:\n    command: ${JSON.stringify(info.executable)}\n    args: [${args.map((a) => JSON.stringify(a)).join(", ")}]`;
  const claudeCli = `claude mcp add sqlmcp -- ${cmdLine}`;

  const httpURL = new URL(info.httpEndpoint || "/mcp", window.location.origin).toString();
  const hdr = info.httpTokenSet ? ` --header "Authorization: Bearer <your token>"` : "";
  const httpCli = `claude mcp add --transport http sqlmcp ${httpURL}${hdr}`;
  const httpJSON = JSON.stringify({ mcpServers: { sqlmcp: { type: "http", url: httpURL, ...(info.httpTokenSet ? { headers: { Authorization: "Bearer <your token>" } } : {}) } } }, null, 2);

  box.innerHTML = `
    <div class="flex items-start gap-3">
      <span class="mt-0.5 text-emerald-500">${icon("check", "w-5 h-5")}</span>
      <div class="min-w-0">
        <div class="text-sm text-white">Embedded MCP server is built into this binary</div>
        <div class="text-xs text-zinc-500 mt-0.5">Transport <span class="text-zinc-300">${escapeHtml(info.transport)}</span> · version ${escapeHtml(info.version)} · ${info.tools.length} tools · run it with <code class="text-zinc-300">--mcp</code>. It shares connections and history with this UI through <code class="text-zinc-300">app.db</code>.</div>
      </div>
    </div>

    ${info.tempBuild ? `<div class="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-300">
      This instance was started with <code>go run</code>, so its executable lives in a temporary build cache and will disappear.
      Build a stable binary first, then use that path in the snippets below:
      <pre class="mt-1 font-mono text-amber-200">go build -o sqlmcp .</pre></div>` : ""}

    <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-xs">
      <dt class="text-zinc-500">Executable</dt><dd class="font-mono text-zinc-200 break-all flex items-start gap-2"><span class="min-w-0">${escapeHtml(info.executable)}</span><button type="button" class="tb-btn icon copy-btn shrink-0" data-copy="${escapeHtml(info.executable)}" title="Copy">${icon("clipboard", "w-3.5 h-3.5")}</button></dd>
      <dt class="text-zinc-500">Data dir</dt><dd class="font-mono text-zinc-200 break-all">${escapeHtml(info.dataDir)}${info.customDataDir ? ` <span class="text-amber-400 font-sans">(custom: the MCP process must be given the same <code>-data</code> flag, included below)</span>` : ` <span class="text-zinc-500 font-sans">(default)</span>`}</dd>
    </dl>

    <div class="flex items-center gap-1 pt-1 text-xs">
      <button type="button" class="tab-btn mcp-mode active px-3 py-1.5 text-zinc-400 hover:text-zinc-200" data-mode="http">HTTP (this server)</button>
      <button type="button" class="tab-btn mcp-mode px-3 py-1.5 text-zinc-400 hover:text-zinc-200" data-mode="stdio">stdio (spawn a process)</button>
    </div>

    <div class="mcp-pane" data-mode="http">
      <p class="text-xs text-zinc-500 mb-2">The running app also speaks MCP over Streamable HTTP at <span class="font-mono text-zinc-300">${escapeHtml(httpURL)}</span>. Agents connect to this process, so there is no second copy of the app and no path to keep in sync. It only works while the app is running.</p>
      <div class="space-y-3">
        ${codeBlock("Claude Code (terminal)", httpCli, "sh")}
        ${codeBlock("Claude Desktop · Cursor · Windsurf · .mcp.json", httpJSON, "json")}
      </div>
      <div class="mt-3 rounded-lg border border-zinc-800 p-3 space-y-2">
        <div class="text-xs text-zinc-300">Access token (optional)</div>
        <p class="text-xs text-zinc-500">Requests from a browser page are already limited to this machine's own origin. A token additionally requires <span class="font-mono">Authorization: Bearer …</span> on every call — use one if the port is reachable from elsewhere.</p>
        <div class="flex gap-2">
          <input id="mcpToken" type="password" autocomplete="off" spellcheck="false" placeholder="${info.httpTokenSet ? "a token is set — type a new one to replace it" : "no token: any local client may connect"}" class="tb-input flex-1 font-mono" />
          <button type="button" id="mcpTokenGen" class="tb-btn">Generate</button>
          <button type="button" id="mcpTokenSave" class="tb-btn">Save</button>
          <button type="button" id="mcpTokenClear" class="tb-btn text-rose-400">Clear</button>
        </div>
      </div>
    </div>

    <div class="mcp-pane hidden" data-mode="stdio">
      <p class="text-xs text-zinc-500 mb-2">The client starts its own copy of the binary and talks over stdin/stdout. Works when the app is not running, but the path must stay valid.</p>
      <div class="space-y-3">
        ${codeBlock("Claude Code (terminal)", claudeCli, "sh")}
        ${codeBlock("Claude Desktop · Cursor · Windsurf · .mcp.json", json, "json")}
        ${codeBlock("Hermes (YAML)", yaml, "yaml")}
      </div>
    </div>

    <div>
      <div class="text-xs text-zinc-400 mb-1.5">Tools exposed to the agent</div>
      <div class="rounded-lg border border-zinc-800 divide-y divide-zinc-800">
        ${info.tools.map((t) => `<div class="px-3 py-2 flex gap-3 text-xs"><code class="text-blue-400 shrink-0 w-36">${escapeHtml(t.name)}</code><span class="text-zinc-400">${escapeHtml(t.description)}</span></div>`).join("")}
      </div>
      <p class="text-xs text-zinc-500 mt-2">Write statements are blocked for agents unless the connection is not read-only <em>and</em> the tool call passes <code>allow_write=true</code>. Every agent query is recorded in History with source <code>mcp</code>.</p>
    </div>`;

  box.querySelectorAll(".mcp-mode").forEach((b) => (b.onclick = () => {
    box.querySelectorAll(".mcp-mode").forEach((x) => x.classList.toggle("active", x === b));
    box.querySelectorAll(".mcp-pane").forEach((p) => p.classList.toggle("hidden", p.dataset.mode !== b.dataset.mode));
  }));
  const tokenInput = box.querySelector("#mcpToken");
  box.querySelector("#mcpTokenGen").onclick = () => {
    const bytes = new Uint8Array(24);
    crypto.getRandomValues(bytes);
    tokenInput.type = "text";
    tokenInput.value = btoa(String.fromCharCode(...bytes)).replace(/[+/=]/g, "").slice(0, 32);
  };
  box.querySelector("#mcpTokenSave").onclick = async () => {
    if (!tokenInput.value.trim()) return;
    await saveSettings({ "mcp.httpToken": tokenInput.value.trim() });
    renderMcpSettings();
  };
  box.querySelector("#mcpTokenClear").onclick = async () => { await saveSettings({ "mcp.httpToken": "" }); renderMcpSettings(); };

  box.querySelectorAll(".copy-btn").forEach((b) => (b.onclick = async () => {
    try { await navigator.clipboard.writeText(b.dataset.copy); } catch {}
    const old = b.innerHTML;
    b.innerHTML = `${icon("check", "w-3.5 h-3.5")}${b.classList.contains("icon") ? "" : "Copied"}`;
    setTimeout(() => (b.innerHTML = old), 900);
  }));
}
$("themeOptions").addEventListener("change", (e) => { if (e.target.name === "theme") { lsSet("theme", e.target.value); applyTheme(e.target.value); } });
$("defaultLimit").onchange = (e) => { state.defaultLimit = Number(e.target.value); lsSet("defaultLimit", state.defaultLimit); };

// VS Code style themes. Each id matches a block in styles.css; swatches are only for the
// picker. "system" follows the OS, switching between Dark+ and Light+.
const THEMES = [
  { id: "system", name: "System", kind: "auto", swatch: ["#1f1f1f", "#ffffff", "#0078d4"] },
  { id: "dark-plus", name: "Dark+", kind: "dark", swatch: ["#1f1f1f", "#252526", "#569cd6"] },
  { id: "light-plus", name: "Light+", kind: "light", swatch: ["#ffffff", "#f3f3f3", "#0000ff"] },
  { id: "monokai", name: "Monokai", kind: "dark", swatch: ["#272822", "#1e1f1c", "#f92672"] },
  { id: "dracula", name: "Dracula", kind: "dark", swatch: ["#282a36", "#21222c", "#ff79c6"] },
  { id: "solarized-dark", name: "Solarized Dark", kind: "dark", swatch: ["#002b36", "#073642", "#268bd2"] },
  { id: "solarized-light", name: "Solarized Light", kind: "light", swatch: ["#fdf6e3", "#eee8d5", "#268bd2"] },
  { id: "github-dark", name: "GitHub Dark", kind: "dark", swatch: ["#0d1117", "#161b22", "#79c0ff"] },
  { id: "github-light", name: "GitHub Light", kind: "light", swatch: ["#ffffff", "#f6f8fa", "#0969da"] },
];
const LEGACY_THEMES = { dark: "dark-plus", light: "light-plus" };
const systemDark = window.matchMedia("(prefers-color-scheme: dark)");

function themePref() {
  const raw = lsGet("theme", "system");
  const id = LEGACY_THEMES[raw] || raw;
  return THEMES.some((t) => t.id === id) ? id : "system";
}

// resolveSkin turns the preference into a concrete theme id.
function resolveSkin(pref) {
  if (pref !== "system") return pref;
  return systemDark.matches ? "dark-plus" : "light-plus";
}

function applyTheme(pref) {
  const skin = resolveSkin(pref);
  const meta = THEMES.find((t) => t.id === skin);
  document.documentElement.dataset.skin = skin;
  document.documentElement.dataset.theme = meta?.kind === "light" ? "light" : "dark";
  renderThemeOptions();
  state.tabs.forEach((t) => t.editor?.refresh());
}

systemDark.addEventListener("change", () => { if (themePref() === "system") applyTheme("system"); });

function renderThemeOptions() {
  const box = $("themeOptions");
  if (!box) return;
  const pref = themePref();
  const active = resolveSkin(pref);
  box.innerHTML = THEMES.map((t) => {
    const on = t.id === pref;
    const sub = t.id === "system" ? `follows OS · ${THEMES.find((x) => x.id === active)?.name}` : t.kind;
    return `<button type="button" class="theme-card ${on ? "active" : ""}" data-theme="${t.id}" title="${escapeHtml(t.name)}">
      <span class="theme-swatch">${t.swatch.map((c) => `<i style="background:${c}"></i>`).join("")}</span>
      <span class="min-w-0"><span class="block truncate">${escapeHtml(t.name)}</span><span class="block text-[10px] text-zinc-500 truncate">${escapeHtml(sub)}</span></span>
    </button>`;
  }).join("");
  box.querySelectorAll(".theme-card").forEach((b) => (b.onclick = () => {
    lsSet("theme", b.dataset.theme);
    applyTheme(b.dataset.theme);
  }));
}

$("defaultLimit").onchange = (e) => { state.defaultLimit = Number(e.target.value); lsSet("defaultLimit", state.defaultLimit); };

// ---------- stats footer ----------

function fmtUptime(sec) {
  const d = Math.floor(sec / 86400), h = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  if (d) return `${d}d ${h}h`;
  if (h) return `${h}h ${m}m`;
  if (m) return `${m}m ${s}s`;
  return `${s}s`;
}
async function pollStats() {
  try {
    const st = await api("/api/stats");
    $("statCpu").textContent = `CPU ${st.cpuPercent.toFixed(1)}%`;
    $("statMem").textContent = `MEM ${st.heapAllocMb.toFixed(1)} / ${st.sysMb.toFixed(0)} MB`;
    $("statGo").textContent = `GR ${st.numGoroutine}`;
    $("statUp").textContent = `up ${fmtUptime(st.uptimeSeconds)}`;
    $("statsBar").classList.remove("text-rose-400");
  } catch {
    $("statCpu").textContent = "CPU —"; $("statMem").textContent = "MEM offline";
    $("statsBar").classList.add("text-rose-400");
  }
}

// ---------- boot ----------

(async function boot() {
  applyTheme(themePref()); // normalises legacy "dark"/"light" values on the way through
  state.collapsed = lsGet("collapsed", {});
  state.sidebarHidden = lsGet("sidebarHidden", false);
  state.defaultLimit = LIMITS.includes(lsGet("defaultLimit", 100)) ? lsGet("defaultLimit", 100) : 100;
  hydrateIcons();
  applySidebarHidden();
  renderSidebar();
  renderTabStrip();
  loadSettings();
  state.chat.open = lsGet("chatOpen", false);
  applyChatOpen();
  renderChatContext();
  pollStats();
  setInterval(pollStats, 2000);
  try {
    await loadConns();
    const last = lsGet("lastConn", null);
    const pick = state.connections.find((c) => c.id === last) || state.connections[0];
    if (pick) await selectConn(pick.id);
  } catch (err) {
    $("sideItems").innerHTML = `<div class="px-2 py-3 text-rose-400 text-xs">${escapeHtml(err.message)}</div>`;
  }
})();
