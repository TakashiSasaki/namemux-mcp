import { call, checkTools, endpoint, explain } from "./client.js";
import { validateOnion } from "./onion.js";
import { render, stamp } from "./results.js";

import { resetPreview } from "./preview.js";

const $ = (id) => document.getElementById(id);
const query = $("query"),
  form = $("lookup"),
  type = $("type"),
  submit = $("submit");
let section = "dns",
  mode = "dns",
  lookup,
  connecting,
  checking,
  copiedTimer,
  torLoaded = false;
const values = { dns: "", registration: "", onion: "" };
const options = { resolver: "compare", source: "auto", validation: "local" };
const dnsNotes = {
  A: "ドメインに対応する IPv4 アドレス",
  AAAA: "ドメインに対応する IPv6 アドレス",
  CNAME: "別名が指すホスト名",
  MX: "メールの配送先と優先度",
  NS: "権威ネームサーバー",
  SOA: "ゾーンの管理情報",
  TXT: "テキスト情報",
  CAA: "証明書の発行を許可した認証局",
  SRV: "サービスの接続先とポート",
  HTTPS: "HTTPS の接続情報",
  SVCB: "サービスの接続情報",
  DS: "DNSSEC の委任署名情報",
  DNSKEY: "DNSSEC の公開鍵",
  DNAME: "サブツリーの別名",
  NAPTR: "名前の変換規則",
  SSHFP: "SSH ホスト鍵の指紋",
  TLSA: "TLS 証明書の関連情報",
  URI: "サービスの接続先 URI",
  LOC: "登録された位置情報",
};
const samples = {
  dns: [
    ["IP アドレス", "example.org", "A", "globe"],
    ["メールサーバー", "google.com", "MX", "mail"],
    ["ネームサーバー", "iana.org", "NS", "server"],
  ],
  registration: [
    ["登録情報", "example.com", "auto", "file"],
    ["RDAP で照会", "iana.org", "rdap", "globe"],
    ["WHOIS で照会", "example.jp", "whois", "server"],
  ],
};
const normalLabel = () => {
  if (mode !== "onion") return "照会する";
  return options.validation === "local" ? "検証する" : "送信して検証";
};

function showDefaults() {
  $("examples").hidden = mode === "onion" || !$("results").hidden || Boolean(lookup);
  $("tor").hidden = section !== "status";
  if (mode === "onion") return;
  document.querySelectorAll("[data-sample]").forEach((button) => {
    const [title, name, kind, symbol] = samples[mode][Number(button.dataset.sample)];
    button.querySelector("b").textContent = title;
    button.querySelector("small").textContent =
      name + " · " + (kind === "auto" ? "自動" : kind.toUpperCase());
    button.querySelector("use").setAttribute("href", "#i-" + symbol);
  });
}
function hints() {
  const compact = matchMedia("(max-width:650px)").matches;
  let label = "ドメイン名",
    placeholder = compact ? "example.org" : "ドメイン名を入力（例：example.org）",
    hint,
    privacy;
  if (mode === "dns") {
    hint = type.value + " は" + dnsNotes[type.value] + "を調べます。";
    if (type.value === "PTR") {
      label = "公開 IP アドレス";
      placeholder = compact ? "公開 IP アドレス" : "公開 IPv4 または IPv6 アドレス";
      hint = "PTR は IP アドレスからホスト名を逆引きします。";
    }
    const who = { compare: "Cloudflare と Google", cloudflare: "Cloudflare", google: "Google" }[
      options.resolver
    ];
    privacy = "照会内容は " + who + " に送信されます。公開情報だけを入力してください。";
  } else if (mode === "registration") {
    hint = {
      auto: "RDAP を優先し、対応する照会先がないときだけ平文の WHOIS を使います。",
      rdap: "HTTPS 対応の RDAP だけを使います。",
      whois: "WHOIS は TCP 43 番ポートで平文の問い合わせを行います。",
    }[options.source];
    privacy = "登録機関には登録対象のドメイン名を送信します。個人の連絡先や応答全文は表示しません。";
  } else {
    label = "Onion v3 アドレス";
    placeholder = "Onion v3 アドレスを入力";
    hint = "56 文字のサービス名と .onion を入力してください。トップページの URL も使えます。";
    privacy =
      options.validation === "local"
        ? "検証はこの端末で完結します。入力したアドレスを NameMux や公開 DNS に送りません。"
        : "検証するアドレスを NameMux サーバーに送信します。公開 DNS や登録機関には送りません。";
    if (options.validation === "server")
      hint = "「送信して検証」を押すと、アドレスを NameMux サーバーに送信します。";
  }
  $("label").textContent = label;
  query.placeholder = placeholder;
  $("hint").textContent = hint;
  $("privacy").textContent = privacy;
  if (section === "onion")
    $("privacy").textContent =
      "認証情報や非公開の URL は入力しないでください。取得画像をサーバーの履歴に保存しません。";
  if (section === "status") $("privacy").textContent = "確認先のアドレスや応答本文は表示しません。";
  if (!lookup) submit.querySelector("span").textContent = normalLabel();
  $("clear").hidden = !query.value;
}
function setOption(group, value) {
  options[group] = value;
  for (const button of document.querySelectorAll("[data-" + group + "]")) {
    button.setAttribute("aria-pressed", String(button.dataset[group] === value));
  }
  hints();
}
function setError(message = "") {
  $("error").textContent = message;
  $("error").hidden = !message;
}
function stop() {
  lookup?.abort();
  lookup = undefined;
  submit.querySelector("span").textContent = normalLabel();
  submit.removeAttribute("aria-busy");
  $("progress").hidden = true;
}
function reset() {
  stop();
  setError();
  $("results").hidden = true;
  $("answer").replaceChildren();
  $("raw").textContent = "";
  document.querySelector(".json").open = false;
  showDefaults();
}
function changePage() {
  const target = location.hash.slice(1);
  values[mode] = query.value;
  section = ["dns", "registration", "onion", "validate", "status"].includes(target) ? target : "dns";
  mode = ["onion", "validate", "status"].includes(section) ? "onion" : section;
  resetPreview();
  $("onion-tabs").hidden = mode !== "onion";
  $("preview").hidden = section !== "onion";
  form.hidden = section === "onion" || section === "status";
  for (const a of $("onion-tabs").querySelectorAll("a")) {
    if (a.hash === "#" + section) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }
  for (const link of document.querySelectorAll(".tabs a")) {
    if (link.id === "tab-" + mode) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }
  $("type-wrap").hidden = mode !== "dns";
  $("dns-options").hidden = mode !== "dns";
  $("registry-options").hidden = mode !== "registration";
  $("onion-options").hidden = mode !== "onion";
  query.value = values[mode];
  if (mode === "onion") {
    setOption("validation", "local");
    if (section === "status" && !torLoaded && !checking) listAliases();
  }
  reset();
  hints();
  if (target === "mcp" && !$("mcp-dialog").open) $("mcp-dialog").showModal();
}
function inputName(value) {
  if (mode === "onion") {
    // Accept only an optional scheme and root slash. Never open a URL.
    if (/^https?:\/\/[^/?#:@]+\/?$/i.test(value))
      return value.replace(/^https?:\/\//i, "").replace(/\/$/, "");
    if (/[\/\\@#:?]/.test(value)) return "";
    return value;
  }
  return value;
}
function isOnion(value) {
  const normalized = value.normalize("NFKC").replace(/[。｡]/g, ".").toLowerCase();
  if (/\.onion(?:\.?$|[\/?#:])/.test(normalized)) return true;
  try {
    return new URL("https://" + value).hostname.replace(/\.$/, "").endsWith(".onion");
  } catch {
    return false;
  }
}
function runError(message) {
  setError(message);
  query.focus();
}
async function perform(e) {
  e.preventDefault();
  if (lookup) {
    reset();
    return;
  }
  reset();
  const name = inputName(query.value.trim());
  if (!name)
    return runError(
      mode === "onion"
        ? "Onion v3 アドレスを入力してください。パスやポートは含めません。"
        : "照会する名前または公開 IP アドレスを入力してください。",
    );
  if (mode !== "onion" && isOnion(name))
    return runError("Onion アドレスは「Onion」タブで検証してください。");
  if (mode !== "onion" && /[\s\/\\@#?%*]/.test(name))
    return runError("URL やワイルドカードを含めずに、公開名を1つ入力してください。");
  const local = mode === "onion" && options.validation === "local";
  const job = new AbortController();
  lookup = job;
  const timeout = setTimeout(() => job.abort(new DOMException("Timeout", "TimeoutError")), 45000);
  submit.setAttribute("aria-busy", "true");
  submit.querySelector("span").textContent = "中止";
  $("progress").textContent = local ? "アドレスを検証中…" : "照会しています…";
  $("progress").hidden = false;
  showDefaults();
  try {
    let result;
    if (mode === "dns") {
      const params = { name, type: type.value };
      if (options.resolver === "compare") result = await call("dns_compare", params, job.signal);
      else result = await call("dns_lookup", { ...params, resolver: options.resolver }, job.signal);
    } else if (mode === "registration") {
      result = await call("domain_registration", { name, source: options.source }, job.signal);
    } else
      result = local ? validateOnion(name) : await call("onion_validate", { address: name }, job.signal);
    if (lookup !== job) return;
    render($("answer"), result, mode, local);
    $("heading").textContent = mode === "onion" ? "検証結果" : "照会結果";
    $("raw").textContent = JSON.stringify(result, null, 2);
    $("results").hidden = false;
    $("results").focus({ preventScroll: true });
    if ($("results").getBoundingClientRect().top > innerHeight - 160)
      $("results").scrollIntoView({ block: "start" });
  } catch (err) {
    if (lookup === job) setError(explain(err));
  } finally {
    clearTimeout(timeout);
    if (lookup === job) {
      stop();
      showDefaults();
    }
  }
}

function torStatus(text, tone = "") {
  $("tor-status").textContent = text;
  $("tor-status").dataset.tone = tone;
}
async function listAliases() {
  checking = true;
  $("check").disabled = true;
  $("alias").disabled = true;
  torStatus("登録されたサービスを確認中…");
  try {
    const result = await call("onion_service_status", {}, AbortSignal.timeout(16000));
    const aliases = result.aliases || [];
    $("alias").replaceChildren(...aliases.map((a) => new Option(a, a)));
    torLoaded = true;
    if (!aliases.length) {
      $("alias").add(new Option("未登録", ""));
      torStatus("登録されたサービスはありません。");
      return;
    }
    $("check").disabled = false;
    $("alias").disabled = false;
    torStatus("応答の取得には最大 45 秒ほどかかります。");
  } catch (err) {
    $("alias").replaceChildren(new Option("未確認", ""));
    $("check").disabled = false;
    torStatus(explain(err), "bad");
  } finally {
    checking = false;
    $("check").textContent = torLoaded ? "応答を確認" : "一覧を再取得";
  }
}
$("check").addEventListener("click", async () => {
  if (checking) return;
  if (!torLoaded) return listAliases();
  checking = true;
  const alias = $("alias").value;
  $("alias").disabled = $("check").disabled = true;
  torStatus("Tor 経由で " + alias + " の応答を確認しています…");
  try {
    const result = await call("onion_service_status", { alias }, AbortSignal.timeout(55000));
    if (result.status === "http_response") {
      torStatus(
        alias + " · HTTP " + result.http_status + " 応答あり · " + stamp(result.observed_at),
        result.http_status < 400 ? "good" : "",
      );
    } else {
      torStatus(
        (result.status === "timeout" ? "タイムアウトしました。" : "応答を確認できませんでした。") +
          " " +
          stamp(result.observed_at),
        "bad",
      );
    }
  } catch (err) {
    torStatus(explain(err), "bad");
  } finally {
    checking = false;
    $("alias").disabled = $("check").disabled = false;
  }
});
$("alias").addEventListener("change", () => torStatus(""));
for (const group of Object.keys(options)) {
  for (const button of document.querySelectorAll("[data-" + group + "]")) {
    button.addEventListener("click", () => {
      reset();
      setOption(group, button.dataset[group]);
    });
  }
}
for (const btn of document.querySelectorAll("[data-sample]")) {
  btn.addEventListener("click", () => {
    const [, name, kind] = samples[mode][Number(btn.dataset.sample)];
    query.value = name;
    if (mode === "dns") type.value = kind;
    else setOption("source", kind);
    hints();
    form.requestSubmit();
  });
}
$("clear").addEventListener("click", () => {
  query.value = "";
  reset();
  hints();
  query.focus();
});
$("dismiss").addEventListener("click", () => {
  reset();
  query.focus();
});
query.addEventListener("input", () => {
  reset();
  hints();
});
type.addEventListener("change", () => {
  reset();
  hints();
});
form.addEventListener("submit", perform);
window.addEventListener("hashchange", changePage);
matchMedia("(max-width:650px)").addEventListener("change", hints);

$("endpoint").textContent = endpoint;
$("config").textContent = JSON.stringify({ mcpServers: { namemux: { url: endpoint } } }, null, 2);
$("connect").addEventListener("click", () => $("mcp-dialog").showModal());
$("guide").addEventListener("click", () => $("help-dialog").showModal());
for (const b of document.querySelectorAll("dialog .close"))
  b.addEventListener("click", () => b.closest("dialog").close());
for (const d of document.querySelectorAll("dialog"))
  d.addEventListener("click", (e) => {
    if (e.target !== d) return;
    const r = d.getBoundingClientRect();
    if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom)
      d.close();
  });
$("mcp-dialog").addEventListener("close", () => {
  if (location.hash === "#mcp") history.replaceState(null, "", location.pathname);
});
$("test").addEventListener("click", async () => {
  if (connecting) return;
  connecting = $("test").disabled = true;
  const text = $("test-result");
  text.textContent = "接続を確認中…";
  text.dataset.tone = "";
  try {
    const { version, tools } = await checkTools();
    text.textContent =
      "接続成功 · NameMux " + version + " · " + tools.length + " ツール\n" + tools.join(" / ");
    text.dataset.tone = "good";
  } catch (err) {
    text.textContent = explain(err);
    text.dataset.tone = "bad";
  } finally {
    connecting = $("test").disabled = false;
  }
});
for (const [button, target] of [
  ["copy-json", "raw"],
  ["copy-config", "config"],
  ["copy-url", "endpoint"],
]) {
  $(button).addEventListener("click", async () => {
    const dialog = $(button).closest("dialog");
    const toast = $("toast");
    (dialog || document.body).append(toast);
    try {
      await navigator.clipboard.writeText($(target).textContent);
      toast.textContent = "コピーしました";
    } catch {
      const selection = getSelection(),
        range = document.createRange();
      range.selectNodeContents($(target));
      selection.removeAllRanges();
      selection.addRange(range);
      toast.textContent = "選択したテキストをコピーしてください";
    }
    clearTimeout(copiedTimer);
    toast.hidden = false;
    copiedTimer = setTimeout(() => (toast.hidden = true), 2300);
  });
}
function network() {
  $("offline").hidden = navigator.onLine;
  if (navigator.onLine && section === "status" && !torLoaded && !checking) listAliases();
}
window.addEventListener("offline", network);
window.addEventListener("online", network);
window.addEventListener("pagehide", () => {
  resetPreview();
  query.value = "";
  values.dns = values.registration = values.onion = "";
  reset();
  setOption("validation", "local");
  torStatus("");
});
changePage();
network();
// A previous visit or a dismissed prompt is not evidence of installation.
// Keep confirmation in memory only and recheck when the tab becomes active.
const standalone = matchMedia("(display-mode: standalone), (display-mode: window-controls-overlay)");
let installPrompt,
  confirmed = false,
  generation = 0;
function showInstall() {
  const already = confirmed || standalone.matches || navigator.standalone === true;
  $("install").hidden = already;
  $("installed").hidden = !already;
  if (already) {
    installPrompt = undefined;
    if ($("install-dialog").open) $("install-dialog").close();
  }
}
function sameApp(app) {
  if (app.platform !== "webapp" || (!app.id && !app.url)) return false;
  try {
    if (app.id && new URL(app.id, location.origin).href !== location.origin + "/") return false;
    if (app.url && new URL(app.url, location.origin).href !== location.origin + "/manifest.webmanifest")
      return false;
    return true;
  } catch {
    return false;
  }
}
async function detectInstallation() {
  const check = ++generation;
  if (standalone.matches || navigator.standalone === true || !navigator.getInstalledRelatedApps) {
    showInstall();
    return;
  }
  try {
    const apps = await navigator.getInstalledRelatedApps();
    if (check !== generation) return;
    confirmed = apps.some(sameApp);
  } catch {
    /* Availability varies by browser and privacy settings. */
  }
  if (check === generation) showInstall();
}
window.addEventListener("beforeinstallprompt", (event) => {
  event.preventDefault();
  generation++;
  installPrompt = event;
  confirmed = false;
  showInstall();
});
window.addEventListener("appinstalled", () => {
  generation++;
  confirmed = true;
  showInstall();
});
standalone.addEventListener("change", detectInstallation);
window.addEventListener("pageshow", detectInstallation);
window.addEventListener("focus", detectInstallation);
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) detectInstallation();
});
$("install").addEventListener("click", async () => {
  if ($("install").hidden) return;
  const current = installPrompt;
  installPrompt = undefined;
  if (current) {
    try {
      await current.prompt();
      await current.userChoice;
      return;
    } catch {}
  }
  await detectInstallation();
  if (!$("install").hidden && !$("install-dialog").open) $("install-dialog").showModal();
});
detectInstallation();
if ("serviceWorker" in navigator && window.isSecureContext) {
  navigator.serviceWorker.register("/sw.js", { scope: "/", updateViaCache: "none" }).catch(() => {
    $("install").title = "インストールの案内（オフライン機能は利用できません）";
  });
}
