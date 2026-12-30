// Внешний экран iPhone Duo (466×678): справа система держит полосу 84 точки — вырез, часы, заряд.
// Содержимое встаёт левее (duo.css), а разделы программы — кнопками в этой полосе, под часами, как в приложениях Apple.
// Один файл — во всех пяти программах Ozon: правишь здесь — копируй в остальные.
(function () {
  const root = document.documentElement;
  const TOP = 256;          // ниже этой высоты полоса свободна (вырез, активности, часы и заряд — выше)
  const ITEM = 56;          // высота кнопки раздела
  const I = {
    box: '<path d="M12 3 4 7v10l8 4 8-4V7z"/><path d="m4 7 8 4 8-4M12 11v10"/>',
    list: '<path d="M9 6h11M9 12h11M9 18h11M4.5 6h.01M4.5 12h.01M4.5 18h.01"/>',
    cal: '<rect x="4" y="5" width="16" height="15" rx="2.5"/><path d="M4 10h16M8.5 3v4M15.5 3v4"/>',
    tag: '<path d="M4 4h8l8 8-8 8-8-8z"/><path d="M8.5 8.5h.01"/>',
    gear: '<path d="M4 7h9M17 7h3M4 17h3M11 17h9"/><circle cx="15" cy="7" r="2"/><circle cx="9" cy="17" r="2"/>',
    home: '<path d="m4 11 8-7 8 7v8.5a.5.5 0 0 1-.5.5H15v-6H9v6H4.5a.5.5 0 0 1-.5-.5z"/>',
    chart: '<path d="M5 20v-7M12 20V4M19 20V9"/>',
    rub: '<path d="M8 20V4h5.5a4.5 4.5 0 0 1 0 9H5.5M5.5 16.5H13"/>',
    pct: '<path d="M18 6 6 18"/><circle cx="7.5" cy="7.5" r="2.5"/><circle cx="16.5" cy="16.5" r="2.5"/>',
    bolt: '<path d="M13 3 5 13.5h6L10 21l9-11h-6.5z"/>',
    data: '<ellipse cx="12" cy="6" rx="7" ry="3"/><path d="M5 6v12c0 1.7 3.1 3 7 3s7-1.3 7-3V6M5 12c0 1.7 3.1 3 7 3s7-1.3 7-3"/>',
    grid: '<rect x="4" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="4" y="13.5" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="13.5" width="6.5" height="6.5" rx="1.5"/>',
    clock: '<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 2"/>',
    hand: '<path d="M4 20l1-4L16 5l3 3L8 19z"/>',
    dots: '<path d="M6 12h.01M12 12h.01M18 12h.01" stroke-width="3"/>',
  };
  const ICON = { new: "box", batches: "list", plan: "cal", prices: "tag", settings: "gear", overview: "home", analytics: "chart", finance: "rub",
    discount: "pct", events: "bolt", data: "data", groups: "grid", journal: "clock", log: "clock", main: "box", home: "pct", orders: "box", bulk: "hand" };
  const svg = (n) => `<svg viewBox="0 0 24 24" aria-hidden="true">${I[n] || I.list}</svg>`;

  const probe = document.createElement("div");
  probe.style.cssText = "position:fixed;visibility:hidden;pointer-events:none;width:0;height:0;top:0;left:0;box-sizing:content-box;" +
    "padding:0 env(safe-area-inset-right,0px) env(safe-area-inset-bottom,0px) env(safe-area-inset-left,0px)";
  let rail, menu, seen = "";
  const tabs = () => [...document.querySelectorAll(".tabs button[data-tab]")];
  const label = (b) => (b.querySelector(".tab-short") || b).textContent.trim();
  const standalone = () => navigator.standalone === true || matchMedia("(display-mode: standalone)").matches;

  function closeMenu() {
    if (!menu || menu.hidden) return;
    menu.hidden = true;
    rail.querySelector(".duo-more")?.setAttribute("aria-expanded", "false");
  }
  function item(b, cls) {
    const x = document.createElement("button");
    x.type = "button";
    x.className = cls;
    x.dataset.duo = b.dataset.tab;
    x.innerHTML = svg(ICON[b.dataset.tab]) + "<span></span>";
    x.lastChild.textContent = label(b);
    x.onclick = () => { closeMenu(); b.click(); };
    return x;
  }
  function build(room) {
    if (!rail) {
      rail = document.createElement("div");       // не nav: «Аналитика» сама переключает все «nav button»
      rail.setAttribute("role", "navigation");
      rail.className = "duo-rail";
      rail.setAttribute("aria-label", "Разделы");
      menu = document.createElement("div");
      menu.className = "duo-menu";
      menu.hidden = true;
      document.body.append(rail, menu);
      document.addEventListener("click", (e) => { if (!e.target.closest(".duo-menu, .duo-more")) closeMenu(); });
      document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeMenu(); });
    }
    const all = tabs(), fit = Math.max(2, Math.floor(room / ITEM));
    const key = fit + "|" + all.map((b) => b.dataset.tab + label(b)).join("|");
    if (key !== seen) {
      seen = key;
      closeMenu();
      const head = all.length > fit ? all.slice(0, fit - 1) : all, rest = all.slice(head.length);
      rail.replaceChildren(...head.map((b) => item(b, "duo-i")));
      menu.replaceChildren(...rest.map((b) => item(b, "duo-mi")));
      if (rest.length) {
        const m = document.createElement("button");
        m.type = "button";
        m.className = "duo-i duo-more";
        m.setAttribute("aria-expanded", "false");
        m.innerHTML = svg("dots") + "<span>Ещё</span>";
        m.onclick = () => { menu.hidden = !menu.hidden; m.setAttribute("aria-expanded", String(!menu.hidden)); };
        rail.append(m);
      }
    }
    mark();
  }
  // какой раздел открыт — смотрим на обычные вкладки программы
  function mark() {
    if (!rail) return;
    const on = tabs().find((b) => b.classList.contains("on"))?.dataset.tab;
    document.querySelectorAll("[data-duo]").forEach((x) => {
      x.classList.toggle("on", x.dataset.duo === on);
      if (x.dataset.duo === on) x.setAttribute("aria-current", "page"); else x.removeAttribute("aria-current");
    });
    rail.querySelector(".duo-more")?.classList.toggle("on", !!menu.querySelector(".on"));
  }
  function fit() {
    const s = getComputedStyle(probe), right = parseFloat(s.paddingRight) || 0, left = parseFloat(s.paddingLeft) || 0;
    const w = root.clientWidth, h = window.innerHeight;
    // полоса только справа и экран узкий — закрытый Duo; у обычного iPhone боком поля одинаковые
    const side = right >= 60 && left < 40 && w <= 600;
    const bottom = Math.max(12, parseFloat(s.paddingBottom) || 0);
    const room = h - TOP - bottom;
    // в самом Safari внизу полосы его кнопки — свои ставим только в приложении с экрана «Домой»
    const bar = side && standalone() && room >= ITEM * 3 && tabs().length > 1;
    root.classList.toggle("duo-in", side);
    root.classList.toggle("duo", bar);
    if (bar) build(room); else closeMenu();
  }
  function start() {
    document.body.append(probe);
    fit();
    new ResizeObserver(fit).observe(probe, { box: "border-box" });
    addEventListener("resize", fit);
    addEventListener("pageshow", fit);
    const nav = document.querySelector(".tabs");
    if (nav) new MutationObserver(mark).observe(nav, { subtree: true, attributes: true, attributeFilter: ["class"] });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", start); else start();
})();
