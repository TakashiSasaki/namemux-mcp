import { call, explain } from "./client.js";
import { validateOnion } from "./onion.js";
import { stamp } from "./results.js";

const $ = (id) => document.getElementById(id);
const input = $("onion-url"),
  picture = $("picture"),
  dialog = $("picture-dialog"),
  large = $("large-picture");
const submit = $("preview-submit"),
  error = $("preview-error"),
  box = $("screenshot");
let active, objectURL;

function discard() {
  if (dialog.open) dialog.close();
  box.hidden = true;
  large.removeAttribute("src");
  picture.removeAttribute("src");
  if (objectURL) URL.revokeObjectURL(objectURL);
  objectURL = undefined;
  $("capture-meta").textContent = "";
  $("capture-note").textContent = "";
}
function pending(value) {
  submit.setAttribute("aria-busy", String(value));
  submit.querySelector("span").textContent = value ? "中止" : "画像で確認";
  $("render-progress").hidden = !value;
  $("render-progress").textContent = value
    ? "Tor 経由で取得し、画像を作成しています。最大で約 1 分かかります。"
    : "";
}

function stop() {
  active?.abort();
  active = undefined;
  pending(false);
  discard();
  error.hidden = true;
  error.textContent = "";
}
export function resetPreview() {
  stop();
  input.value = "";
  $("clear-url").hidden = true;
}

function parse(raw) {
  const value = raw.trim();
  if (!value || /[\s\\\u0000-\u001f\u007f]/.test(value)) return;
  // Validate the literal authority before constructing a URL. Never navigate to it.
  const matched = /^(https?):\/\/([a-z2-7]{56}\.onion)(?::(80|443))?(?=[/?#]|$)/i.exec(value);
  if (!matched || !validateOnion(matched[2]).valid) return;
  const protocol = matched[1].toLowerCase();
  if (matched[3] && matched[3] !== (protocol === "https" ? "443" : "80")) return;
  try {
    const url = new URL(value);
    if (url.hostname !== matched[2].toLowerCase() || url.username || url.password || url.port) return;
    url.hash = "";
    if (url.href.length <= 2048) return url.href;
  } catch {}
}

function warn(text) {
  error.textContent = text;
  error.hidden = false;
}
function failure(result) {
  const code = result.http_status ? "HTTP " + result.http_status + " · " : "";
  return (
    code +
    ({
      redirect: "転送が返されました。転送先の取得は行いません。",
      unsupported_content:
        "プレビューできるのは HTML ページです。添付ファイルや圧縮された応答は表示できません。",
      too_large: "HTML が上限の 512 KiB を超えました。",
      read_failed: "ページ本文を読み取れませんでした。",
      timeout: "Tor 経由の取得がタイムアウトしました。",
      unreachable: "接続できませんでした。サービスの稼働状況と URL の http / https を確認してください。",
    }[result.status] || "ページ画像を取得できませんでした。")
  );
}

$("preview").addEventListener("submit", async (event) => {
  event.preventDefault();
  if (active) {
    stop();
    return;
  }
  stop();
  const url = parse(input.value);
  if (!url) {
    input.focus();
    warn(
      "有効な Onion v3 の URL を http:// または https:// から入力してください。ユーザー名・パスワード・標準以外のポートは使用できません。",
    );
    return;
  }
  const job = new AbortController();
  active = job;
  pending(true);
  const timer = setTimeout(() => job.abort(new DOMException("Timeout", "TimeoutError")), 59000);
  try {
    const { metadata, image } = await call("onion_preview", { url }, job.signal);
    if (active !== job) return;
    if (metadata.status !== "rendered") return warn(failure(metadata));
    if (
      !image ||
      !["image/png", "image/jpeg"].includes(image.mimeType) ||
      image.mimeType !== metadata.mime_type ||
      typeof image.data !== "string" ||
      image.data.length > 524288 ||
      metadata.width !== 1200 ||
      metadata.height !== 800
    ) {
      return warn("受け取った画像の形式を確認できませんでした。");
    }
    const decoded = Uint8Array.from(atob(image.data), (c) => c.charCodeAt(0));
    objectURL = URL.createObjectURL(new Blob([decoded], { type: image.mimeType }));
    picture.src = objectURL;
    await picture.decode();
    if (active !== job) return;
    if (picture.naturalWidth !== 1200 || picture.naturalHeight !== 800) throw new Error("image size");
    $("capture-meta").textContent = "HTTP " + metadata.http_status + " · " + stamp(metadata.observed_at);
    $("capture-note").textContent =
      "Tor 経由で取得した先頭の 1200 × 800 px です。表示内容は取得先が提供したもので、画像内のリンクは開きません。";
    box.hidden = false;
    box.focus({ preventScroll: true });
    if (box.getBoundingClientRect().top > innerHeight - 230) box.scrollIntoView({ block: "start" });
  } catch (e) {
    if (active === job) {
      discard();
      warn(explain(e));
    }
  } finally {
    clearTimeout(timer);
    if (active === job) {
      active = undefined;
      pending(false);
    }
  }
});
function enlarge() {
  if (!objectURL) return;
  large.src = objectURL;
  dialog.showModal();
}
$("expand").addEventListener("click", enlarge);
$("open-picture").addEventListener("click", enlarge);
dialog.addEventListener("close", () => large.removeAttribute("src"));
$("clear-url").addEventListener("click", () => {
  resetPreview();
  input.focus();
});
$("close-picture").addEventListener("click", () => {
  discard();
  input.focus();
});
input.addEventListener("input", () => {
  stop();
  $("clear-url").hidden = !input.value;
});
