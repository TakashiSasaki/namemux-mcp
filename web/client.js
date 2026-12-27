// A single stateless MCP client shared by the page's forms. No bearer token or persisted session.
let nextID = 0;
let protocol = "";
let opening;
export const endpoint = new URL("/mcp", location.origin).href;

async function send(method, params, { notification = false, signal } = {}) {
  const body = { jsonrpc: "2.0", method, params };
  if (!notification) body.id = ++nextID;
  const headers = { "Content-Type": "application/json", Accept: "application/json, text/event-stream" };
  if (protocol && method !== "initialize") headers["MCP-Protocol-Version"] = protocol;
  const response = await fetch(endpoint, {
    method: "POST",
    mode: "same-origin",
    redirect: "error",
    credentials: "omit",
    cache: "no-store",
    referrerPolicy: "no-referrer",
    headers,
    body: JSON.stringify(body),
    signal,
  });
  if (!response.ok) throw new Error("HTTP " + response.status);
  if (notification) return;
  const packet = await response.json();
  if (packet.jsonrpc !== "2.0" || packet.id !== body.id || packet.error || !packet.result) {
    throw new Error("invalid MCP response");
  }
  return packet.result;
}

async function initialize() {
  const signal = AbortSignal.timeout(15000);
  const server = await send(
    "initialize",
    {
      protocolVersion: "2025-11-25",
      capabilities: {},
      clientInfo: { name: "namemux-web", version: "0.3.0" },
    },
    { signal },
  );
  if (typeof server.protocolVersion !== "string" || !server.capabilities?.tools)
    throw new Error("MCP tools unavailable");
  protocol = server.protocolVersion;
  await send("notifications/initialized", {}, { notification: true, signal });
  return server.serverInfo;
}

async function ready() {
  if (!opening)
    opening = initialize().catch((err) => {
      opening = undefined;
      protocol = "";
      throw err;
    });
  return opening;
}

export async function checkTools() {
  const info = await ready();
  const result = await send("tools/list", {}, { signal: AbortSignal.timeout(12000) });
  return { version: info.version, tools: result.tools.map((item) => item.name) };
}

export async function call(name, args, signal) {
  await ready();
  const result = await send("tools/call", { name, arguments: args }, { signal });
  if (result.isError) throw new Error(result.content?.[0]?.text || "tool error");
  if (!result.structuredContent) throw new Error("invalid result");
  if (name === "onion_preview")
    return {
      metadata: result.structuredContent,
      image: result.content?.find((item) => item.type === "image"),
    };
  return result.structuredContent;
}

// Never insert service-supplied HTML or echo raw inputs and registry errors.
export function explain(err) {
  const text = String(err.message || "");
  if (!navigator.onLine) return "オフラインです。接続を確認してからもう一度お試しください。";
  if (err.name === "TimeoutError" || /deadline|timeout/i.test(text))
    return "照会がタイムアウトしました。時間をおいてから再度お試しください。";
  if (/preview busy|preview rate limited/.test(text))
    return "画像を作成中のリクエストがあります。6 秒以上おいてから再度お試しください。";
  if (/offline renderer/.test(text))
    return "HTML を画像に変換できませんでした。時間をおいて再度お試しください。";
  if (/rate limited|HTTP 429|HTTP 503/.test(text))
    return "照会が集中しています。少し待ってからもう一度お試しください。";
  if (/no HTTPS RDAP service/.test(text))
    return "このドメインの RDAP 照会先が見つかりません。平文での送信を許可する場合は WHOIS を選んでください。";
  if (/WHOIS/.test(text))
    return "WHOIS の応答を取得または解釈できませんでした。RDAP での照会もお試しください。";
  if (/registry|bootstrap|RDAP/.test(text))
    return "登録機関の情報を取得できませんでした。時間をおいて再度お試しください。";
  if (/PTR requires/.test(text)) return "PTR には公開 IPv4 または IPv6 アドレスを入力してください。";
  if (/onion_validate/.test(text)) return "Onion アドレスは「Onion」タブで検証してください。";
  if (/supply one|public suffix|registrable|invalid params|invalid name/.test(text))
    return "公開ドメイン名を1つ入力してください。URL、パス、ワイルドカードは使えません。";
  if (/^HTTP [45]\d\d$/.test(text))
    return "照会できませんでした（" + text + "）。時間をおいてからもう一度お試しください。";
  if (/DNS|resolver/.test(text)) return "DNS の応答を取得できませんでした。別の照会先をお試しください。";
  return "照会できませんでした。通信状況と入力内容を確認してください。";
}
