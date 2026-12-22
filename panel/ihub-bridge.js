// ihub host bridge for Agent Office: exposes the `globalThis.magpie` contract
// expected by app.js, backed by ihub's /api/settings and /api/agent-office/options,
// and keeps documentElement[data-theme] + CSS tokens in sync with dark/light mode.
(() => {
  const themeListeners = []
  const DARK_TOKENS = {
    bg: "#0d0f11",
    fg: "#e6e8ea",
    card: "#14181c",
    line: "#232a31",
    muted: "#93a0ad",
    accent: "#7cc4ff",
  }
  const LIGHT_TOKENS = {
    bg: "#ffffff",
    fg: "#1d1d1f",
    card: "#f6f6f7",
    line: "#e5e5ea",
    muted: "#6e6e73",
    accent: "#4f46e5",
  }

  const mql = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null
  let explicitTheme = "" // "dark" | "light" | "" (from ihub wall.yaml)

  function isDark() {
    if (explicitTheme === "dark") return true
    if (explicitTheme === "light") return false
    // Default to dark (ihub's default theme) until wall.yaml reports otherwise.
    return mql ? mql.matches : true
  }

  function setExplicitTheme(value) {
    const v = String(value || "").toLowerCase()
    if (v !== "dark" && v !== "light") return
    if (explicitTheme === v && currentTheme.dark === (v === "dark")) return
    explicitTheme = v
    const dark = v === "dark"
    currentTheme = { ...currentTheme, dark, tokens: applyTheme(dark) }
    notify()
  }

  function applyTheme(dark) {
    const tokens = dark ? DARK_TOKENS : LIGHT_TOKENS
    const root = document.documentElement
    root.dataset.theme = dark ? "dark" : "light"
    root.style.colorScheme = dark ? "dark" : "light"
    root.style.setProperty("--magpie-bg", tokens.bg)
    root.style.setProperty("--magpie-fg", tokens.fg)
    root.style.setProperty("--magpie-card", tokens.card)
    root.style.setProperty("--magpie-line", tokens.line)
    root.style.setProperty("--magpie-muted", tokens.muted)
    root.style.setProperty("--magpie-accent", tokens.accent)
    return tokens
  }

  let currentTheme = {
    dark: isDark(),
    lang: (navigator.language || "en").toLowerCase().startsWith("zh") ? "zh" : "en",
    tokens: applyTheme(isDark()),
  }

  function notify() {
    for (const fn of themeListeners) {
      try { fn(currentTheme) } catch {}
    }
  }

  if (mql) {
    const onScheme = () => {
      if (explicitTheme) return
      const dark = isDark()
      if (dark === currentTheme.dark) return
      currentTheme = { ...currentTheme, dark, tokens: applyTheme(dark) }
      notify()
    }
    if (mql.addEventListener) mql.addEventListener("change", onScheme)
    else if (mql.addListener) mql.addListener(onScheme)
  }

  async function detectTheme() {
    let lang = currentTheme.lang
    try {
      const [settingsRes, optsRes] = await Promise.all([
        fetch("/api/settings", { cache: "no-store" }).catch(() => null),
        fetch("/api/agent-office/options", { cache: "no-store" }).catch(() => null),
      ])
      if (settingsRes && settingsRes.ok) {
        const payload = await settingsRes.json()
        const settings = (payload && payload.settings) || payload || {}
        const uiLang = String(settings.ui_language || "").toLowerCase()
        if (uiLang) lang = uiLang.startsWith("zh") ? "zh" : "en"
      }
      if (optsRes && optsRes.ok) {
        const data = await optsRes.json()
        const hostTheme = String((data && data.theme) || "").toLowerCase()
        if (hostTheme === "light" || hostTheme === "dark") explicitTheme = hostTheme
      }
    } catch {}
    const dark = isDark()
    currentTheme = { dark, lang, tokens: applyTheme(dark) }
    return currentTheme
  }

  const ready = detectTheme()

  window.addEventListener("storage", (e) => {
    if (e.key === "ihub.lang" && e.newValue) {
      const lang = String(e.newValue).toLowerCase().startsWith("zh") ? "zh" : "en"
      currentTheme = { ...currentTheme, lang }
      notify()
    }
    if ((e.key === "ihub.theme" || e.key === "theme") && e.newValue) {
      const v = String(e.newValue).toLowerCase()
      if (v === "dark" || v === "light") {
        explicitTheme = v
        const dark = isDark()
        currentTheme = { ...currentTheme, dark, tokens: applyTheme(dark) }
        notify()
      }
    }
  })

  // The workbench posts its own day/night choice on load and on every switch (`ihub:theme`).
  window.addEventListener("message", (e) => {
    if (e.source !== window.parent) return
    const m = e.data
    if (m && typeof m === "object" && m.type === "ihub:theme") setExplicitTheme(m.theme)
  })

  globalThis.magpie = {
    ready,
    get theme() { return currentTheme },
    _syncTheme: setExplicitTheme,
    context: {},
    onTheme(fn) {
      if (typeof fn === "function") themeListeners.push(fn)
    },
    onAction() {},
    options: {
      async get() {
        const res = await fetch("/api/agent-office/options", { cache: "no-store" })
        if (!res.ok) return {}
        const data = await res.json()
        return (data && data.options) || data || {}
      },
      async set(next) {
        const res = await fetch("/api/agent-office/options", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(next || {}),
        })
        if (!res.ok) throw new Error("Options update failed")
        const data = await res.json()
        return (data && data.options) || data || {}
      },
    },
    async read(name) {
      throw new Error("no read " + name)
    },
  }
})()
