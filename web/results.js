function element(name, text, className) {
  const node = document.createElement(name);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}
function panel(title, badge, tone) {
  const box = element("article", undefined, "result box");
  const header = element("div", undefined, "result-title");
  const label = element("span", badge, "badge");
  label.dataset.tone = tone;
  header.append(element("h3", title), label);
  box.append(header);
  return box;
}
export function stamp(raw) {
  const value = new Date(raw);
  if (!raw || !Number.isFinite(value.valueOf())) return "時刻不明";
  return value.toISOString().slice(0, 19).replace("T", " ") + " UTC";
}
function when(result) {
  const parts = ["取得 " + stamp(result.observed_at)];
  if (result.cached) parts.push("キャッシュを使用");
  if (result.cache_expires_at) parts.push("再利用期限 " + stamp(result.cache_expires_at));
  return parts.join("  ·  ");
}
function note(box, text) {
  box.append(element("p", text, "note"));
}

const dnsStatus = {
  ok: ["回答あり", "good"],
  nodata: ["該当レコードなし", ""],
  nxdomain: ["名前が存在しません", "warn"],
  unavailable: ["照会失敗", "bad"],
  incomplete: ["回答が不完全です", "warn"],
  servfail: ["DNS サーバーエラー", "bad"],
  refused: ["照会拒否", "warn"],
};

function dns(row) {
  const info = dnsStatus[row.status] || [String(row.status), "warn"];
  const provider = row.resolver === "google" ? "Google Public DNS" : "Cloudflare";
  const box = panel(provider, info[0], info[1]);
  if (row.records?.length) {
    const grid = element("table");
    grid.setAttribute("aria-label", provider + " の DNS 回答");
    const titles = ["名前", "種類", "値", "TTL (秒)"];
    const head = element("thead"),
      labels = element("tr"),
      body = element("tbody");
    for (const title of titles) {
      const cell = element("th", title);
      cell.scope = "col";
      labels.append(cell);
    }
    head.append(labels);
    for (const record of row.records) {
      const tr = element("tr");
      [record.name, record.type, record.data, record.ttl_at_fetch_seconds].forEach((value, i) => {
        const td = element("td", value);
        td.dataset.label = titles[i];
        tr.append(td);
      });
      body.append(tr);
    }
    grid.append(head, body);
    box.append(grid);
  }
  if (row.status === "nodata") note(box, "この名前に " + row.type + " のレコードはありません。");
  if (row.status === "unavailable") note(box, row.reason || "時間をおいて再度お試しください。");
  if (row.observed_at)
    note(
      box,
      when(row) +
        (row.status === "unavailable" ? "" : "  ·  AD フラグ " + (row.resolver_ad ? "あり" : "なし")),
    );
  return box;
}

function registry(r) {
  const found = r.status === "found";
  const box = panel(r.domain, found ? "登録情報あり" : "登録情報なし", found ? "good" : "warn");
  const list = element("dl");
  for (const [label, value] of [
    ["取得元", r.source.toUpperCase() + " · " + r.server],
    ["登録事業者", r.registrar],
    ["登録日", r.created],
    ["更新日", r.updated],
    ["有効期限", r.expires],
    ["ネームサーバー", r.nameservers],
    ["登録状態", r.domain_status],
  ]) {
    if (value?.length)
      list.append(element("dt", label), element("dd", Array.isArray(value) ? value.join("\n") : value));
  }
  box.append(list);
  if (!found) note(box, "この回答だけでは取得可能なドメインかどうかを判断できません。");
  note(box, when(r));
  return box;
}

function onion(r, local) {
  const issues = {
    "checksum mismatch": "チェックサムが一致しません。入力した文字列を確認してください。",
    "unsupported address version": "このアドレスのバージョンは v3 ではありません。",
    "invalid base32 service label": "アドレスには英字と数字の 2 〜 7 が使えます。",
    "non-ASCII service label": "半角の英字と数字を使用してください。",
  };
  const card = panel(
    "Onion v3",
    r.valid ? "形式は有効です" : "形式が無効です",
    r.valid ? "good" : "bad",
  );
  note(
    card,
    r.valid
      ? "Base32、バージョン、チェックサムを確認しました。接続先への通信は行っていません。"
      : issues[r.reason] || "56 文字のサービス名と末尾の .onion を入力してください。",
  );
  note(
    card,
    local ? "この端末で検証しました。アドレスは送信していません。" : "NameMux サーバーで検証しました。",
  );
  return card;
}

export function render(target, result, mode, local) {
  target.replaceChildren();
  if (mode === "registration") return target.append(registry(result));
  if (mode === "onion") return target.append(onion(result, local));
  if (result.outcome) {
    const labels = {
      agree: ["回答が一致", "good"],
      different: ["回答に差異あり", "warn"],
      inconclusive: ["比較できません", "warn"],
    };
    const first = result.results.find((r) => r.question);
    const [badge, tone] = labels[result.outcome];
    const panelEl = panel(first ? first.question + " · " + first.type : "DNS 比較", badge, tone);
    note(
      panelEl,
      result.outcome === "inconclusive"
        ? "両方の照会先から完全な回答を取得できませんでした。"
        : "レコードの順序と TTL を除いて比較しています。",
    );
    target.append(panelEl);
    for (const row of result.results) target.append(dns(row));
  } else {
    const box = dns(result);
    box.querySelector("h3").textContent += " · " + result.question + " " + result.type;
    target.append(box);
  }
}
