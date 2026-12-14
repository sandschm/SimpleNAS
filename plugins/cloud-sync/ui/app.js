/* Cloud-Sync plugin page: plain JS, no build step. Talks to the plugin
   through /api/v1/plugins/cloud-sync/api (the core checks the session). */
(() => {
  'use strict'
  const API = '/api/v1/plugins/cloud-sync/api'
  const PLACEHOLDER = '••••••'
  const DEFAULT_EXCLUDE = '.recycle/**\n.DS_Store\n._*\nThumbs.db\ndesktop.ini\n.Trash*/**\n.Spotlight-V100/**\n.fseventsd/**\n.TemporaryItems/**'
  const PRESETS = { hourly: '0 * * * *', daily: '0 4 * * *', weekly: '0 4 * * 0', monthly: '0 4 1 * *' }

  // ------------------------------------------------------------------ i18n
  const I18N = {
    de: {
      loading: 'Lädt…', remotes: 'Remotes', tasks: 'Aufträge', addRemote: 'Remote hinzufügen', addTask: 'Auftrag anlegen', refresh: 'Aktualisieren',
      rcloneMissing: 'rclone ist nicht installiert. Plugin deaktivieren und erneut aktivieren, damit der Install-Hook es nachinstalliert.',
      noRemotes: 'Noch kein Remote.', noRemotesHint: 'Ein Remote ist die Verbindung zu einem Cloud-Speicher oder Server (Zugangsdaten, Endpunkt).',
      noTasks: 'Noch kein Auftrag.', noTasksHint: 'Ein Auftrag verbindet einen lokalen Ordner mit einem Pfad in einem Remote und läuft manuell oder nach Zeitplan.',
      name: 'Name', type: 'Typ', test: 'Testen', edit: 'Bearbeiten', delete: 'Löschen', testing: 'Verbindung wird geprüft…', entries: 'Einträge', sample: 'z. B.', usedBy: 'Verwendet von',
      used: 'belegt', of: 'von', free: 'frei',
      direction: 'Richtung', mode: 'Modus', schedule: 'Zeitplan', lastRun: 'Letzter Lauf', run: 'Jetzt ausführen', dryRun: 'Probelauf', force: 'Erzwingen', resync: 'Resync', cancel: 'Abbrechen', runs: 'Läufe', running: 'läuft', never: 'noch nie', manualOnly: 'manuell',
      'dir.push': 'NAS → Cloud', 'dir.pull': 'Cloud → NAS', 'dir.bisync': 'Beidseitig',
      'mode.sync': 'Spiegeln', 'mode.copy': 'Kopieren', 'mode.syncHelp': 'rclone sync: das Ziel wird zur Kopie der Quelle, überzählige Dateien im Ziel werden gelöscht. Leere Quelle → Sicherheitsstopp.', 'mode.copyHelp': 'rclone copy: neue und geänderte Dateien werden kopiert, im Ziel wird nie gelöscht.', 'mode.bisyncHelp': 'rclone bisync: Änderungen beider Seiten werden zusammengeführt; der erste Lauf ist ein Resync.',
      'preset.none': 'Kein Zeitplan (nur manuell)', 'preset.hourly': 'Stündlich', 'preset.daily': 'Täglich 04:00', 'preset.weekly': 'Wöchentlich (So 04:00)', 'preset.monthly': 'Monatlich (1., 04:00)', 'preset.custom': 'Eigener Cron-Ausdruck',
      cron: 'Cron-Ausdruck', cronHint: 'Minute Stunde Tag Monat Wochentag, z. B. 30 2 * * 1-5', timeout: 'Zeitlimit (Minuten)', timeoutHint: '0 = 12 Stunden; höchstens 1440.', enabled: 'Zeitplan aktiv', enabledHint: 'Deaktiviert bleibt der Zeitplan angelegt, läuft aber nicht.',
      exclude: 'Ausschlüsse', excludeHint: 'Ein rclone-Filtermuster je Zeile; Zeilen ohne Vorzeichen gelten als Ausschluss (- Muster).', bwlimit: 'Bandbreitenlimit', bwlimitHint: 'Leer = globale Einstellung; z. B. 2M oder 08:00,512k 19:00,10M 23:00,off.',
      remote: 'Remote', remotePath: 'Pfad im Remote', remotePathHint: 'Ordner im Remote, z. B. backup/fotos (leer = Wurzel).', localPath: 'Lokaler Ordner', localPathHint: 'Muss existieren und unter einer Freigabe, einem Datenträger oder /srv, /home, /media, /mnt liegen.', pickLocation: 'Freigabe oder Datenträger wählen…', shares: 'Freigaben', mounts: 'Datenträger', notMounted: 'nicht eingehängt',
      save: 'Speichern', close: 'Schließen', confirm: 'Bestätigen',
      confirmDeleteRemote: 'Remote „{name}“ löschen? Die Zugangsdaten werden aus rclone.conf entfernt.', confirmDeleteTask: 'Auftrag „{name}“ samt Zeitplan und Lauf-Historie löschen? Dateien bleiben unberührt.',
      confirmForce: 'Den Sicherheitsstopp übergehen und „{name}“ spiegeln? Eine leere Quelle leert dann das Ziel.', confirmResync: 'Resync für „{name}“ erzwingen? rclone gleicht beide Seiten neu ab (keine Löschungen, Konflikte werden dupliziert).',
      deleted: 'Gelöscht.', saved: 'Gespeichert.', started: 'Lauf gestartet.', cancelled: 'Abbruch angefordert.', fixErrors: 'Bitte die markierten Felder prüfen.',
      'state.success': 'OK', 'state.failed': 'Fehler', 'state.running': 'Läuft', 'trigger.manual': 'manuell', 'trigger.schedule': 'Zeitplan', duration: 'Dauer', dryRunTag: 'Probelauf', resyncTag: 'Resync',
      log: 'Protokoll', noLog: 'Kein Protokoll.', noRuns: 'Noch keine Läufe.', command: 'Befehl', runsOf: 'Läufe von „{name}“',
      remoteName: 'Name des Remotes', remoteNameHint: 'Buchstaben, Ziffern, _ . - ; später nicht änderbar.', remoteType: 'Typ',
      oauthHelp: 'Token auf einem Rechner mit Browser holen: rclone installieren (rclone.org), dann', oauthHelp2: 'ausführen, im Browser anmelden und das ausgegebene JSON unten einfügen.',
      discoverDrives: 'Laufwerke ermitteln', discovering: 'Frage Microsoft Graph…', pickDrive: 'Laufwerk wählen…', noDrives: 'Keine Laufwerke gefunden.', obscureHelper: 'Passwort verschleiern (für Optionen wie pass = …)', obscure: 'Verschleiern', plain: 'Klartext', obscured: 'Verschleiert (in die Optionen übernehmen)',
      secretKept: 'Leer lassen, um den gespeicherten Wert zu behalten.', typeFixed: 'Der Typ lässt sich nach dem Anlegen nicht ändern.', rcloneVersion: 'rclone', settingsHint: 'Globale Einstellungen (parallele Übertragungen, Bandbreite, Protokollstufe) stehen unter dieser Seite im Abschnitt „Einstellungen“.',
      'err.generic': 'Fehler', 'err.not_found': 'Nicht gefunden', 'err.running': 'Der Auftrag läuft gerade.', 'err.in_use': 'Remote wird noch verwendet', 'err.not_running': 'Der Auftrag läuft nicht.', 'err.admin_required': 'Nur für Administratoren.', 'err.rclone_missing': 'rclone ist nicht installiert.',
    },
    en: {
      loading: 'Loading…', remotes: 'Remotes', tasks: 'Tasks', addRemote: 'Add remote', addTask: 'Add task', refresh: 'Refresh',
      rcloneMissing: 'rclone is not installed. Disable and re-enable the plugin so the install hook installs it.',
      noRemotes: 'No remote yet.', noRemotesHint: 'A remote is the connection to a cloud storage or server (credentials, endpoint).',
      noTasks: 'No task yet.', noTasksHint: 'A task links a local folder to a path in a remote and runs manually or on a schedule.',
      name: 'Name', type: 'Type', test: 'Test', edit: 'Edit', delete: 'Delete', testing: 'Checking the connection…', entries: 'entries', sample: 'e.g.', usedBy: 'Used by',
      used: 'used', of: 'of', free: 'free',
      direction: 'Direction', mode: 'Mode', schedule: 'Schedule', lastRun: 'Last run', run: 'Run now', dryRun: 'Dry run', force: 'Force', resync: 'Resync', cancel: 'Cancel', runs: 'Runs', running: 'running', never: 'never', manualOnly: 'manual',
      'dir.push': 'NAS → cloud', 'dir.pull': 'Cloud → NAS', 'dir.bisync': 'Two-way',
      'mode.sync': 'Mirror', 'mode.copy': 'Copy', 'mode.syncHelp': 'rclone sync: the destination becomes a copy of the source; extra files in the destination are deleted. Empty source → safety stop.', 'mode.copyHelp': 'rclone copy: new and changed files are copied, nothing is ever deleted in the destination.', 'mode.bisyncHelp': 'rclone bisync: changes on both sides are merged; the first run is a resync.',
      'preset.none': 'No schedule (manual only)', 'preset.hourly': 'Hourly', 'preset.daily': 'Daily 04:00', 'preset.weekly': 'Weekly (Sun 04:00)', 'preset.monthly': 'Monthly (1st, 04:00)', 'preset.custom': 'Custom cron expression',
      cron: 'Cron expression', cronHint: 'minute hour day month weekday, e.g. 30 2 * * 1-5', timeout: 'Time limit (minutes)', timeoutHint: '0 = 12 hours; at most 1440.', enabled: 'Schedule active', enabledHint: 'A disabled schedule stays configured but does not run.',
      exclude: 'Excludes', excludeHint: 'One rclone filter pattern per line; lines without a sign are excludes (- pattern).', bwlimit: 'Bandwidth limit', bwlimitHint: 'Empty = global setting; e.g. 2M or 08:00,512k 19:00,10M 23:00,off.',
      remote: 'Remote', remotePath: 'Path in the remote', remotePathHint: 'Folder in the remote, e.g. backup/photos (empty = root).', localPath: 'Local folder', localPathHint: 'Must exist and lie under a share, a mount or /srv, /home, /media, /mnt.', pickLocation: 'Pick a share or drive…', shares: 'Shares', mounts: 'Drives', notMounted: 'not mounted',
      save: 'Save', close: 'Close', confirm: 'Confirm',
      confirmDeleteRemote: 'Delete remote “{name}”? Its credentials are removed from rclone.conf.', confirmDeleteTask: 'Delete task “{name}” with its schedule and run history? Files are not touched.',
      confirmForce: 'Override the safety stop and mirror “{name}”? An empty source will then empty the destination.', confirmResync: 'Force a resync of “{name}”? rclone re-aligns both sides (no deletions, conflicts are duplicated).',
      deleted: 'Deleted.', saved: 'Saved.', started: 'Run started.', cancelled: 'Cancellation requested.', fixErrors: 'Please check the highlighted fields.',
      'state.success': 'OK', 'state.failed': 'Failed', 'state.running': 'Running', 'trigger.manual': 'manual', 'trigger.schedule': 'schedule', duration: 'Duration', dryRunTag: 'dry run', resyncTag: 'resync',
      log: 'Log', noLog: 'No log.', noRuns: 'No runs yet.', command: 'Command', runsOf: 'Runs of “{name}”',
      remoteName: 'Remote name', remoteNameHint: 'Letters, digits, _ . - ; cannot be changed later.', remoteType: 'Type',
      oauthHelp: 'Get the token on a computer with a browser: install rclone (rclone.org), then run', oauthHelp2: 'sign in in the browser and paste the printed JSON below.',
      discoverDrives: 'Discover drives', discovering: 'Asking Microsoft Graph…', pickDrive: 'Pick a drive…', noDrives: 'No drives found.', obscureHelper: 'Obscure a password (for options like pass = …)', obscure: 'Obscure', plain: 'Plain text', obscured: 'Obscured (paste into the options)',
      secretKept: 'Leave empty to keep the stored value.', typeFixed: 'The type cannot be changed after creation.', rcloneVersion: 'rclone', settingsHint: 'Global settings (parallel transfers, bandwidth, log level) are in the “Settings” section below this page.',
      'err.generic': 'Error', 'err.not_found': 'Not found', 'err.running': 'The task is running.', 'err.in_use': 'Remote still in use', 'err.not_running': 'The task is not running.', 'err.admin_required': 'Administrators only.', 'err.rclone_missing': 'rclone is not installed.',
    },
  }
  function detectLocale() {
    try {
      const stored = localStorage.getItem('simplenas.locale')
      if (stored === 'de' || stored === 'en') return stored
    } catch { /* no storage */ }
    return (navigator.language || '').toLowerCase().startsWith('de') ? 'de' : 'en'
  }
  let locale = detectLocale()
  const t = (key, vars) => {
    let s = (I18N[locale] && I18N[locale][key]) || I18N.en[key] || key
    if (vars) for (const k of Object.keys(vars)) s = s.replace('{' + k + '}', String(vars[k]))
    return s
  }
  const lt = (text, fallback = '') => {
    if (!text) return fallback
    if (typeof text === 'string') return text
    return text[locale] || text.en || Object.values(text)[0] || fallback
  }
  document.documentElement.lang = locale

  // ----------------------------------------------------------------- theme
  function syncTheme() {
    let theme = ''
    try { theme = window.parent && window.parent !== window ? window.parent.document.documentElement.dataset.theme || '' : '' } catch { /* cross-origin */ }
    if (!theme) theme = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
    document.documentElement.dataset.theme = theme
  }
  syncTheme()
  try {
    if (window.parent && window.parent !== window) {
      new MutationObserver(syncTheme).observe(window.parent.document.documentElement, { attributes: true, attributeFilter: ['data-theme', 'lang'] })
      window.parent.addEventListener('storage', () => { const l = detectLocale(); if (l !== locale) { locale = l; renderApp() } })
    }
  } catch { /* fine */ }

  // ------------------------------------------------------------------- api
  class ApiError extends Error {
    constructor(status, code, message, field) { super(message); this.status = status; this.code = code; this.field = field }
  }
  // The core protects writes with a CSRF token tied to the session; the SPA
  // got it at login, this page asks /api/v1/auth/me for it.
  let csrf = ''
  async function loadCsrf() {
    try {
      const res = await fetch('/api/v1/auth/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
      if (res.ok) csrf = ((await res.json()) || {}).csrf || ''
    } catch { /* keep the old token */ }
    return csrf
  }
  async function api(method, path, body, retried = false) {
    const headers = { Accept: 'application/json' }
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    if (method !== 'GET') {
      if (!csrf) await loadCsrf()
      headers['X-CSRF-Token'] = csrf
    }
    const res = await fetch(API + path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), credentials: 'same-origin' })
    if (res.status === 204) return null
    const text = await res.text()
    let data = null
    try { data = text ? JSON.parse(text) : null } catch { data = { error: text } }
    if (!res.ok) {
      if (res.status === 403 && data && data.code === 'csrf' && !retried) {
        csrf = ''
        await loadCsrf()
        return api(method, path, body, true)
      }
      throw new ApiError(res.status, (data && data.code) || 'error', (data && data.error) || res.statusText, data && data.field)
    }
    return data
  }
  function errText(e) {
    if (e instanceof ApiError) {
      const k = 'err.' + e.code
      const known = I18N.en[k] ? t(k) : ''
      if (known && e.message && e.message !== known && !/^(not found)$/i.test(e.message)) return known + ': ' + e.message
      return known || e.message || t('err.generic')
    }
    return (e && e.message) || String(e)
  }

  // ------------------------------------------------------------------- dom
  function h(tag, props, ...children) {
    const el = document.createElement(tag)
    if (props) for (const [k, v] of Object.entries(props)) {
      if (v === undefined || v === null || v === false) continue
      if (k === 'class') el.className = v
      else if (k === 'html') el.innerHTML = v
      else if (k.startsWith('on')) el.addEventListener(k.slice(2).toLowerCase(), v)
      else if (k === 'value') el.value = v
      else if (k === 'checked' || k === 'disabled' || k === 'selected' || k === 'readOnly') el[k] = v
      else el.setAttribute(k, v === true ? '' : v)
    }
    for (const c of children.flat()) {
      if (c === null || c === undefined || c === false) continue
      el.append(c instanceof Node ? c : document.createTextNode(String(c)))
    }
    return el
  }
  const ICONS = {
    cloud: '<path d="M17.5 19H9a7 7 0 1 1 6.71-9h1.79a4.5 4.5 0 1 1 0 9Z"/>',
    sync: '<path d="M9 20H4v-2a4 4 0 0 1 4-4h12"/><path d="m16 11 3 3-3 3"/><path d="M15 4h5v2a4 4 0 0 1-4 4H4"/><path d="m8 13-3-3 3-3"/>',
    plus: '<path d="M5 12h14"/><path d="M12 5v14"/>',
    refresh: '<path d="M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"/><path d="M8 16H3v5"/>',
    play: '<polygon points="6 3 20 12 6 21 6 3"/>',
    flask: '<path d="M10 2v7.527a2 2 0 0 1-.211.896L4.72 20.55a1 1 0 0 0 .9 1.45h12.76a1 1 0 0 0 .9-1.45l-5.069-10.127A2 2 0 0 1 14 9.527V2"/><path d="M8.5 2h7"/><path d="M7 16h10"/>',
    stop: '<rect x="5" y="5" width="14" height="14" rx="2"/>',
    history: '<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/><path d="M12 7v5l4 2"/>',
    pencil: '<path d="M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z"/><path d="m15 5 4 4"/>',
    trash: '<path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/>',
    check: '<path d="M20 6 9 17l-5-5"/>',
    alert: '<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/><path d="M12 9v4"/><path d="M12 17h.01"/>',
    plug: '<path d="M12 22v-5"/><path d="M9 8V2"/><path d="M15 8V2"/><path d="M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z"/>',
    x: '<path d="M18 6 6 18"/><path d="m6 6 12 12"/>',
    down: '<path d="m6 9 6 6 6-6"/>',
    right: '<path d="m9 18 6-6-6-6"/>',
    info: '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/>',
    folder: '<path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>',
    zap: '<path d="M4 14a1 1 0 0 1-.78-1.63l9.9-10.2a.5.5 0 0 1 .86.46l-1.92 6.02A1 1 0 0 0 13 10h7a1 1 0 0 1 .78 1.63l-9.9 10.2a.5.5 0 0 1-.86-.46l1.92-6.02A1 1 0 0 0 11 14z"/>',
  }
  const icon = (name, size = 16) => h('span', { class: 'ico', html: `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" style="vertical-align:-3px">${ICONS[name] || ''}</svg>` })

  const fmtDate = (iso) => { if (!iso) return ''; const d = new Date(iso); return isNaN(d) ? iso : d.toLocaleString(locale === 'de' ? 'de-DE' : 'en-GB', { dateStyle: 'medium', timeStyle: 'short' }) }
  const fmtDuration = (a, b) => { if (!a || !b) return ''; const s = Math.max(0, Math.round((Date.parse(b) - Date.parse(a)) / 1000)); return s < 60 ? s + ' s' : s < 3600 ? Math.floor(s / 60) + ' min ' + (s % 60) + ' s' : Math.floor(s / 3600) + ' h ' + Math.floor((s % 3600) / 60) + ' min' }
  const fmtBytes = (n) => { if (n === undefined || n === null) return ''; const u = ['B', 'KiB', 'MiB', 'GiB', 'TiB']; let i = 0; let f = Number(n); while (f >= 1024 && i < u.length - 1) { f /= 1024; i++ } return (i ? f.toFixed(1) : f) + ' ' + u[i] }
  const runState = (r) => !r ? 'none' : r.ok === null || r.ok === undefined ? 'running' : r.ok ? 'success' : 'failed'
  const stateClass = (s) => s === 'success' ? 'success' : s === 'failed' ? 'danger' : s === 'running' ? 'accent' : ''

  function toast(msg, kind = 'info') {
    const el = h('div', { class: 'toast ' + kind }, msg)
    document.getElementById('toasts').append(el)
    setTimeout(() => el.remove(), kind === 'error' ? 7000 : 3500)
  }

  // ----------------------------------------------------------------- state
  const state = { status: null, types: [], remotes: [], inUse: {}, tasks: [], locations: { shares: [], mounts: [], roots: [] }, tests: {}, loaded: false, error: '' }
  let timer = null
  const anyRunning = () => state.tasks.some((x) => x.running)

  async function load(silent = false) {
    try {
      const [status, remotes, tasks] = await Promise.all([api('GET', '/status'), api('GET', '/remotes'), api('GET', '/tasks')])
      state.status = status
      state.remotes = remotes.remotes || []
      state.inUse = remotes.in_use || {}
      state.tasks = tasks.tasks || []
      state.error = ''
      if (!state.types.length) state.types = (await api('GET', '/remote-types')).types || []
      try { state.locations = await api('GET', '/locations') } catch { /* optional */ }
    } catch (e) {
      state.error = errText(e)
      if (!silent) toast(state.error, 'error')
    } finally {
      state.loaded = true
    }
    renderApp()
    if (drawer.task) await refreshDrawer(true)
    if (timer) clearTimeout(timer)
    timer = setTimeout(() => load(true), anyRunning() || drawer.task ? 3000 : 20000)
  }

  // ---------------------------------------------------------------- render
  function renderApp() {
    const app = document.getElementById('app')
    // keep the horizontal scroll of the tables across re-renders (polling)
    const scrolls = [...app.querySelectorAll('.card.pad-0')].map((c) => c.scrollLeft)
    app.replaceChildren()
    queueMicrotask(() => app.querySelectorAll('.card.pad-0').forEach((c, i) => { if (scrolls[i]) c.scrollLeft = scrolls[i] }))
    if (!state.loaded) { app.append(h('div', { class: 'small muted' }, t('loading'))); return }
    if (state.error && !state.status) { app.append(h('div', { class: 'alert danger' }, icon('alert'), h('span', null, state.error))); return }
    const st = state.status || {}
    const strip = h('div', { class: 'status-strip' },
      st.rclone && st.rclone.available
        ? h('span', { class: 'badge success', title: st.rclone.path || '' }, icon('check', 12), st.rclone.version || 'rclone')
        : h('span', { class: 'badge danger' }, icon('alert', 12), 'rclone'),
      h('span', { class: 'badge' }, `${state.remotes.length} ${t('remotes')}`),
      h('span', { class: 'badge' }, `${state.tasks.length} ${t('tasks')}`),
      (st.running || []).length ? h('span', { class: 'badge accent' }, h('span', { class: 'spinner' }), ' ', (st.running || []).join(', ')) : null,
    )
    app.append(h('div', { class: 'flex between wrap' }, strip, h('div', { class: 'btn-row' },
      h('button', { class: 'btn sm', title: t('refresh'), onClick: () => load() }, icon('refresh')),
      h('button', { class: 'btn sm', onClick: () => openRemoteEditor(null) }, icon('plus'), t('addRemote')),
      h('button', { class: 'btn sm primary', disabled: !state.remotes.length, onClick: () => openTaskEditor(null) }, icon('plus'), t('addTask')),
    )))
    if (st.rclone && !st.rclone.available) app.append(h('div', { class: 'alert danger' }, icon('alert'), h('span', null, t('rcloneMissing'))))
    app.append(renderRemotes(), renderTasks())
    app.append(h('p', { class: 'xs muted' }, icon('info', 12), ' ', t('settingsHint')))
  }

  function typeLabel(typeName) { const rt = state.types.find((x) => x.type === typeName); return rt ? rt.label : typeName }

  function renderRemotes() {
    const card = h('div', { class: 'card pad-0' })
    card.append(h('div', { class: 'card-head' }, h('h2', null, icon('cloud', 18), t('remotes')), h('span', { class: 'badge' }, state.remotes.length)))
    if (!state.remotes.length) {
      card.append(h('div', { class: 'empty' }, icon('cloud', 28), h('div', null, t('noRemotes')), h('div', { class: 'small mt-1' }, t('noRemotesHint'))))
      return card
    }
    const tbody = h('tbody')
    for (const r of state.remotes) {
      const users = state.inUse[r.name] || []
      const test = state.tests[r.name]
      tbody.append(h('tr', null,
        h('td', null, h('div', { class: 'bold' }, r.name), users.length ? h('div', { class: 'xs muted' }, `${t('usedBy')}: ${users.join(', ')}`) : null),
        h('td', null, h('div', { class: 'small' }, typeLabel(r.form === 'custom' ? 'custom' : r.type)), h('div', { class: 'xs muted mono' }, r.type)),
        h('td', { class: 'actions' },
          h('button', { class: 'btn sm icon ghost', title: t('test'), disabled: test && test.pending, onClick: () => testRemote(r.name) }, test && test.pending ? h('span', { class: 'spinner' }) : icon('plug')),
          h('button', { class: 'btn sm icon ghost', title: t('edit'), onClick: () => openRemoteEditor(r) }, icon('pencil')),
          h('button', { class: 'btn sm icon ghost danger-text', title: t('delete'), disabled: users.length > 0, onClick: () => deleteRemote(r) }, icon('trash')),
        ),
      ))
      if (test && !test.pending) {
        const about = test.about || {}
        const parts = [test.message]
        if (test.sample && test.sample.length) parts.push(`${t('sample')} ${test.sample.join(', ')}`)
        if (about.total) parts.push(`${fmtBytes(about.used)} ${t('used')} ${t('of')} ${fmtBytes(about.total)}${about.free ? `, ${fmtBytes(about.free)} ${t('free')}` : ''}`)
        tbody.append(h('tr', { class: 'detail' }, h('td', { colspan: 3 }, h('div', { class: 'alert ' + (test.ok ? 'success' : 'danger') }, icon(test.ok ? 'check' : 'alert'), h('div', { class: 'small' }, parts.map((x) => h('div', null, x)))))))
      }
    }
    card.append(h('table', { class: 'tbl' }, h('thead', null, h('tr', null, h('th', null, t('name')), h('th', null, t('type')), h('th'))), tbody))
    return card
  }

  function dirBadge(task) {
    const arrow = task.direction === 'push' ? '→' : task.direction === 'pull' ? '←' : '⇄'
    return h('div', { class: 'dir truncate', title: `${task.local_path} ${arrow} ${task.remote}:${task.remote_path || ''}` }, h('span', null, task.local_path), h('span', { class: 'arrow' }, arrow), h('span', null, `${task.remote}:${task.remote_path || ''}`))
  }
  function scheduleLabel(task) {
    if (!task.cron) return t('manualOnly')
    const preset = Object.keys(PRESETS).find((k) => PRESETS[k] === task.cron)
    return preset ? t('preset.' + preset) : task.cron
  }
  function isSafetyStop(run) { return !!run && run.ok === false && /Sicherheitsstopp|Safety stop/.test(run.message || '') }

  function renderTasks() {
    const card = h('div', { class: 'card pad-0' })
    card.append(h('div', { class: 'card-head' }, h('h2', null, icon('sync', 18), t('tasks')), h('span', { class: 'badge' }, state.tasks.length)))
    if (!state.tasks.length) {
      card.append(h('div', { class: 'empty' }, icon('sync', 28), h('div', null, t('noTasks')), h('div', { class: 'small mt-1' }, t('noTasksHint'))))
      return card
    }
    const tbody = h('tbody')
    for (const task of state.tasks) {
      const last = task.last_run
      const s = task.running ? 'running' : runState(last)
      tbody.append(h('tr', null,
        h('td', { style: 'max-width: 340px' }, h('div', { class: 'bold' }, task.name), dirBadge(task)),
        h('td', null, h('span', { class: 'badge' }, t('dir.' + task.direction)), task.direction !== 'bisync' ? h('div', { class: 'xs muted mt-1' }, t('mode.' + task.mode)) : null),
        h('td', { class: 'small' }, h('div', null, scheduleLabel(task)), task.cron ? h('div', { class: 'xs muted mono nowrap' }, task.cron, task.enabled ? '' : ' · ' + t('preset.none')) : null),
        h('td', null, last || task.running
          ? [h('span', { class: 'badge ' + stateClass(s) }, s === 'running' ? h('span', { class: 'spinner' }) : null, t('state.' + s)),
            last ? h('div', { class: 'xs muted mt-1' }, fmtDate(last.started), last.dry_run ? ' · ' + t('dryRunTag') : '') : null,
            last && last.message && s !== 'running' ? h('div', { class: 'xs truncate', style: 'max-width: 320px', title: last.message }, last.message) : null,
            isSafetyStop(last) && !task.running && task.direction !== 'bisync' ? h('button', { class: 'btn sm mt-1 warn-text', onClick: () => forceRun(task) }, icon('zap'), t('force')) : null]
          : h('span', { class: 'small muted' }, t('never'))),
        h('td', { class: 'actions' },
          task.running
            ? h('button', { class: 'btn sm icon ghost danger-text', title: t('cancel'), onClick: () => cancelRun(task) }, icon('stop'))
            : [h('button', { class: 'btn sm icon ghost', title: t('run'), onClick: () => startRun(task, {}) }, icon('play')),
              h('button', { class: 'btn sm icon ghost', title: t('dryRun'), onClick: () => startRun(task, { dry_run: true }) }, icon('flask'))],
          h('button', { class: 'btn sm icon ghost', title: t('runs'), onClick: () => openDrawer(task) }, icon('history')),
          h('button', { class: 'btn sm icon ghost', title: t('edit'), disabled: task.running, onClick: () => openTaskEditor(task) }, icon('pencil')),
          h('button', { class: 'btn sm icon ghost danger-text', title: t('delete'), disabled: task.running, onClick: () => deleteTask(task) }, icon('trash')),
        ),
      ))
    }
    card.append(h('table', { class: 'tbl', style: 'min-width: 900px' }, h('thead', null, h('tr', null, h('th', null, t('name')), h('th', null, t('direction')), h('th', null, t('schedule')), h('th', null, t('lastRun')), h('th'))), tbody))
    return card
  }

  // --------------------------------------------------------------- actions
  async function testRemote(name) {
    state.tests[name] = { pending: true }
    renderApp()
    try { state.tests[name] = await api('POST', `/remotes/${encodeURIComponent(name)}/test`) } catch (e) { state.tests[name] = { ok: false, message: errText(e) } }
    renderApp()
  }
  async function deleteRemote(r) {
    if (!(await confirmDialog(t('confirmDeleteRemote', { name: r.name }), true))) return
    try { await api('DELETE', `/remotes/${encodeURIComponent(r.name)}`); delete state.tests[r.name]; toast(t('deleted'), 'success'); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function deleteTask(task) {
    if (!(await confirmDialog(t('confirmDeleteTask', { name: task.name }), true))) return
    try { await api('DELETE', `/tasks/${encodeURIComponent(task.id)}`); toast(t('deleted'), 'success'); if (drawer.task && drawer.task.id === task.id) closeDrawer(); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function startRun(task, opts) {
    try { await api('POST', `/tasks/${encodeURIComponent(task.id)}/run`, opts); toast(t('started'), 'success'); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function forceRun(task) { if (await confirmDialog(t('confirmForce', { name: task.name }), true)) await startRun(task, { force: true }) }
  async function resyncRun(task) { if (await confirmDialog(t('confirmResync', { name: task.name }), false)) await startRun(task, { resync: true }) }
  async function cancelRun(task) {
    try { await api('POST', `/tasks/${encodeURIComponent(task.id)}/cancel`); toast(t('cancelled')); await load(true) } catch (e) { toast(errText(e), 'error') }
  }

  // ----------------------------------------------------------------- modal
  function modal(title, body, footer, size = '') {
    const root = document.getElementById('modal-root')
    const close = () => { root.replaceChildren(); if (!drawer.task) document.body.classList.remove('has-overlay'); document.removeEventListener('keydown', onKey) }
    const onKey = (e) => { if (e.key === 'Escape') close() }
    const box = h('div', { class: 'modal ' + size, role: 'dialog', 'aria-modal': 'true' },
      h('div', { class: 'modal-head' }, h('h2', null, title), h('button', { class: 'btn ghost icon', type: 'button', 'aria-label': t('close'), onClick: close }, icon('x'))),
      h('div', { class: 'modal-body' }, body),
      footer ? h('div', { class: 'modal-foot' }, footer) : null)
    root.replaceChildren(h('div', { class: 'overlay', onMousedown: (e) => { if (e.target === e.currentTarget) close() } }, box))
    document.body.classList.add('has-overlay')
    document.addEventListener('keydown', onKey)
    return close
  }
  function confirmDialog(message, danger) {
    return new Promise((resolve) => {
      let close
      const done = (ok) => { close(); resolve(ok) }
      close = modal(t('confirm'), h('p', null, message), [
        h('button', { class: 'btn', type: 'button', onClick: () => done(false) }, t('cancel')),
        h('button', { class: 'btn ' + (danger ? 'danger' : 'primary'), type: 'button', onClick: () => done(true) }, t('confirm')),
      ], 'sm')
    })
  }
  function field(label, input, hint, key, required) {
    const wrap = h('div', { class: 'field', 'data-field': key || '' }, h('label', null, label, required ? h('span', { class: 'danger-text' }, ' *') : null), input)
    if (hint) wrap.append(h('span', { class: 'hint' }, hint))
    return wrap
  }
  function showErrors(form, errors) {
    for (const f of form.querySelectorAll('.field')) { f.classList.remove('has-error'); const e = f.querySelector('.hint.err'); if (e) e.remove() }
    for (const [key, msg] of Object.entries(errors)) {
      const f = form.querySelector(`.field[data-field="${key}"]`)
      if (f) { f.classList.add('has-error'); f.append(h('span', { class: 'hint err' }, msg)) }
    }
  }

  // --------------------------------------------------------- remote editor
  function openRemoteEditor(existing) {
    const editing = !!existing
    const form = h('form', { novalidate: true })
    const nameInput = h('input', { type: 'text', value: editing ? existing.name : '', disabled: editing, maxlength: 64, autocomplete: 'off' })
    const typeSelect = h('select', { disabled: editing })
    const groups = { cloud: locale === 'de' ? 'Cloud-Dienste' : 'Cloud services', server: locale === 'de' ? 'Server' : 'Servers', special: locale === 'de' ? 'Speziell' : 'Special' }
    for (const g of ['cloud', 'server', 'special']) {
      const og = h('optgroup', { label: groups[g] })
      for (const rt of state.types.filter((x) => x.group === g)) og.append(h('option', { value: rt.type }, rt.label))
      typeSelect.append(og)
    }
    typeSelect.value = editing ? existing.form : (state.types[0] || {}).type
    const fieldsBox = h('div', { class: 'form-grid mt-2' })
    const inputs = {}
    function renderFields() {
      fieldsBox.replaceChildren()
      for (const k of Object.keys(inputs)) delete inputs[k]
      const rt = state.types.find((x) => x.type === typeSelect.value)
      if (!rt) return
      if (rt.help) fieldsBox.append(h('div', { class: 'alert info span-2' }, icon('info'), h('span', null, lt(rt.help))))
      if (rt.oauth) fieldsBox.append(h('div', { class: 'alert info span-2' }, icon('info'), h('div', null, t('oauthHelp'), ' ', h('code', null, `rclone authorize "${rt.type}"`), ' ', t('oauthHelp2'))))
      const values = editing ? existing.fields || {} : {}
      for (const f of rt.fields) {
        const val = values[f.key] !== undefined ? values[f.key] : f.default !== undefined ? f.default : ''
        let input
        if (f.type === 'bool') {
          input = h('input', { type: 'checkbox', checked: !!val })
          inputs[f.key] = () => input.checked
          fieldsBox.append(h('div', { class: 'field', 'data-field': f.key }, h('label', { class: 'check' }, input, lt(f.label)), f.help ? h('span', { class: 'hint' }, lt(f.help)) : null))
          continue
        }
        if (f.type === 'select') {
          input = h('select', null, f.options.map((o) => h('option', { value: o.value }, lt(o.label, o.value))))
          input.value = String(val)
          inputs[f.key] = () => input.value
        } else if (f.type === 'text') {
          input = h('textarea', { placeholder: f.placeholder || '', rows: f.key === 'extra' ? 6 : 4 })
          input.value = String(val)
          inputs[f.key] = () => input.value
        } else if (f.type === 'int') {
          input = h('input', { type: 'number', value: String(val), step: 1 })
          inputs[f.key] = () => (input.value === '' ? '' : Number(input.value))
        } else {
          input = h('input', { type: f.type === 'password' ? 'password' : 'text', value: String(val), placeholder: f.placeholder || '', autocomplete: 'off' })
          inputs[f.key] = () => input.value
        }
        const hints = [f.help ? lt(f.help) : '', f.secret && editing && val === PLACEHOLDER ? t('secretKept') : ''].filter(Boolean).join(' ')
        const wrap = field(lt(f.label), input, hints, f.key, f.required)
        if (f.type === 'text' || f.key === 'extra') wrap.classList.add('span-2')
        if (f.key === 'remote' && rt.type === 'crypt') {
          const dl = h('datalist', { id: 'remotes-dl' }, state.remotes.filter((r) => !editing || r.name !== existing.name).map((r) => h('option', { value: r.name + ':' })))
          input.setAttribute('list', 'remotes-dl')
          wrap.append(dl)
        }
        fieldsBox.append(wrap)
        if (rt.type === 'onedrive' && f.key === 'drive_id') {
          const btn = h('button', { class: 'btn sm', type: 'button' }, t('discoverDrives'))
          const out = h('div', { class: 'small mt-1' })
          btn.addEventListener('click', async () => {
            btn.disabled = true
            out.replaceChildren(h('span', { class: 'spinner' }), ' ', t('discovering'))
            try {
              const tok = inputs.token ? inputs.token() : ''
              const body = tok && tok !== PLACEHOLDER ? { token: tok } : { remote: editing ? existing.name : '' }
              const res = await api('POST', '/onedrive/drives', body)
              const drives = res.drives || []
              if (!drives.length) { out.textContent = t('noDrives'); return }
              const sel = h('select', null, h('option', { value: '' }, t('pickDrive')), drives.map((d) => h('option', { value: d.id, 'data-type': d.drive_type }, `${d.name || d.id} (${d.drive_type}${d.owner ? ', ' + d.owner : ''})`)))
              sel.addEventListener('change', () => {
                const o = sel.selectedOptions[0]
                if (!o || !o.value) return
                input.value = o.value
                const dt = fieldsBox.querySelector('.field[data-field="drive_type"] select')
                if (dt) dt.value = o.dataset.type === 'business' ? 'business' : o.dataset.type === 'documentLibrary' ? 'documentLibrary' : 'personal'
              })
              out.replaceChildren(sel)
            } catch (e) { out.replaceChildren(h('span', { class: 'danger-text' }, errText(e))) } finally { btn.disabled = false }
          })
          wrap.append(h('div', { class: 'mt-1' }, btn), out)
        }
      }
      if (rt.type === 'custom') {
        const plain = h('input', { type: 'password', placeholder: t('plain'), autocomplete: 'off' })
        const result = h('input', { type: 'text', readOnly: true, placeholder: t('obscured') })
        const btn = h('button', { class: 'btn sm', type: 'button', onClick: async () => { try { const r = await api('POST', '/obscure', { value: plain.value }); result.value = r.obscured; result.select() } catch (e) { toast(errText(e), 'error') } } }, icon('zap'), t('obscure'))
        fieldsBox.append(h('div', { class: 'field span-2' }, h('label', null, t('obscureHelper')), h('div', { class: 'inline' }, plain, btn), result))
      }
    }
    typeSelect.addEventListener('change', renderFields)
    renderFields()
    form.append(h('div', { class: 'form-grid' },
      field(t('remoteName'), nameInput, editing ? '' : t('remoteNameHint'), 'name', true),
      field(t('remoteType'), typeSelect, editing ? t('typeFixed') : '', 'type', true)), fieldsBox)
    const saveBtn = h('button', { class: 'btn primary', type: 'button', onClick: () => form.requestSubmit() }, t('save'))
    form.addEventListener('submit', async (e) => {
      e.preventDefault()
      showErrors(form, {})
      const fields = {}
      for (const [k, get] of Object.entries(inputs)) fields[k] = get()
      saveBtn.disabled = true
      try {
        if (editing) await api('PUT', `/remotes/${encodeURIComponent(existing.name)}`, { fields })
        else await api('POST', '/remotes', { name: nameInput.value.trim(), type: typeSelect.value, fields })
        toast(t('saved'), 'success')
        close()
        delete state.tests[editing ? existing.name : nameInput.value.trim()]
        await load(true)
      } catch (err) {
        if (err instanceof ApiError && err.field) { showErrors(form, { [err.field]: err.message }); toast(t('fixErrors'), 'error') } else toast(errText(err), 'error')
      } finally { saveBtn.disabled = false }
    })
    const close = modal(editing ? `${t('edit')}: ${existing.name}` : t('addRemote'), form, [h('button', { class: 'btn', type: 'button', onClick: () => close() }, t('cancel')), saveBtn])
    ;(editing ? fieldsBox.querySelector('input,select,textarea') : nameInput)?.focus()
  }

  // ----------------------------------------------------------- task editor
  function openTaskEditor(existing) {
    const editing = !!existing
    const v = existing || { name: '', remote: (state.remotes[0] || {}).name || '', remote_path: '', local_path: '', direction: 'push', mode: 'sync', exclude: DEFAULT_EXCLUDE, bwlimit: '', cron: '', timeout_minutes: 0, enabled: true }
    const form = h('form', { novalidate: true })
    const name = h('input', { type: 'text', value: v.name, maxlength: 60 })
    const local = h('input', { type: 'text', value: v.local_path, placeholder: '/srv/data/…' })
    const loc = h('select', null, h('option', { value: '' }, t('pickLocation')))
    const shares = state.locations.shares || [], mounts = state.locations.mounts || []
    if (shares.length) loc.append(h('optgroup', { label: t('shares') }, shares.map((s) => h('option', { value: s.path }, `${s.name} (${s.path})`))))
    if (mounts.length) loc.append(h('optgroup', { label: t('mounts') }, mounts.map((m) => h('option', { value: m.path }, `${m.label || m.path}${m.mounted ? '' : ' – ' + t('notMounted')}`))))
    loc.addEventListener('change', () => { if (loc.value) { local.value = loc.value; local.focus() } })
    const remote = h('select', null, state.remotes.map((r) => h('option', { value: r.name }, `${r.name} (${r.type})`)))
    remote.value = v.remote
    const rpath = h('input', { type: 'text', value: v.remote_path, placeholder: 'backup/fotos' })
    const dir = h('select', null, ['push', 'pull', 'bisync'].map((d) => h('option', { value: d }, t('dir.' + d))))
    dir.value = v.direction
    const mode = h('select', null, ['sync', 'copy'].map((m) => h('option', { value: m }, t('mode.' + m))))
    mode.value = v.mode || 'sync'
    const modeHint = h('span', { class: 'hint' })
    const modeField = h('div', { class: 'field', 'data-field': 'mode' }, h('label', null, t('mode')), mode, modeHint)
    const updateMode = () => { const bi = dir.value === 'bisync'; mode.disabled = bi; modeHint.textContent = bi ? t('mode.bisyncHelp') : t('mode.' + mode.value + 'Help') }
    dir.addEventListener('change', updateMode); mode.addEventListener('change', updateMode); updateMode()
    const exclude = h('textarea', { rows: 5 }); exclude.value = v.exclude || ''
    const bw = h('input', { type: 'text', value: v.bwlimit || '', placeholder: '2M' })
    const presetOf = (cron) => !cron ? 'none' : Object.keys(PRESETS).find((k) => PRESETS[k] === cron) || 'custom'
    const preset = h('select', null, ['none', 'hourly', 'daily', 'weekly', 'monthly', 'custom'].map((p) => h('option', { value: p }, t('preset.' + p))))
    preset.value = presetOf(v.cron)
    const cron = h('input', { type: 'text', class: 'mono', value: v.cron || '' })
    const timeout = h('input', { type: 'number', min: 0, max: 1440, step: 1, value: String(v.timeout_minutes || 0) })
    const enabled = h('input', { type: 'checkbox', checked: v.enabled !== false })
    const schedBox = h('div', { class: 'form-grid mt-2' })
    const updatePreset = () => {
      const p = preset.value
      if (p === 'none') cron.value = ''
      else if (p !== 'custom') cron.value = PRESETS[p]
      cron.disabled = p !== 'custom'
      schedBox.classList.toggle('hidden', p === 'none')
    }
    preset.addEventListener('change', updatePreset)
    schedBox.append(field(t('timeout'), timeout, t('timeoutHint'), 'timeout_minutes'), h('div', { class: 'field', 'data-field': 'enabled' }, h('label', { class: 'check' }, enabled, t('enabled')), h('span', { class: 'hint' }, t('enabledHint'))))
    form.append(
      h('div', { class: 'form-grid' },
        field(t('name'), name, '', 'name', true),
        field(t('direction'), dir, '', 'direction', true),
        h('div', { class: 'field span-2', 'data-field': 'local_path' }, h('label', null, t('localPath'), h('span', { class: 'danger-text' }, ' *')), h('div', { class: 'inline' }, local, loc), h('span', { class: 'hint' }, t('localPathHint'))),
        field(t('remote'), remote, '', 'remote', true),
        field(t('remotePath'), rpath, t('remotePathHint'), 'remote_path'),
        modeField,
        field(t('bwlimit'), bw, t('bwlimitHint'), 'bwlimit'),
        h('div', { class: 'field span-2', 'data-field': 'exclude' }, h('label', null, t('exclude')), exclude, h('span', { class: 'hint' }, t('excludeHint'))),
      ),
      h('div', { class: 'form-grid mt-2' }, field(t('schedule'), preset, '', 'preset'), field(t('cron'), cron, t('cronHint'), 'cron')),
      schedBox)
    updatePreset()
    const saveBtn = h('button', { class: 'btn primary', type: 'button', onClick: () => form.requestSubmit() }, t('save'))
    form.addEventListener('submit', async (e) => {
      e.preventDefault()
      showErrors(form, {})
      const body = { name: name.value.trim(), remote: remote.value, remote_path: rpath.value.trim(), local_path: local.value.trim(), direction: dir.value, mode: mode.value, exclude: exclude.value, bwlimit: bw.value.trim(), cron: preset.value === 'none' ? '' : cron.value.trim(), timeout_minutes: Number(timeout.value) || 0, enabled: enabled.checked }
      saveBtn.disabled = true
      try {
        if (editing) await api('PUT', `/tasks/${encodeURIComponent(existing.id)}`, body)
        else await api('POST', '/tasks', body)
        toast(t('saved'), 'success')
        close()
        await load(true)
      } catch (err) {
        if (err instanceof ApiError && err.field) { showErrors(form, { [err.field]: err.message }); toast(t('fixErrors'), 'error') } else toast(errText(err), 'error')
      } finally { saveBtn.disabled = false }
    })
    const close = modal(editing ? `${t('edit')}: ${existing.name}` : t('addTask'), form, [h('button', { class: 'btn', type: 'button', onClick: () => close() }, t('cancel')), saveBtn])
    name.focus()
  }

  // ----------------------------------------------------------- runs drawer
  const drawer = { task: null, runs: [], expanded: '', logs: {} }
  async function openDrawer(task) {
    drawer.task = task; drawer.runs = []; drawer.expanded = ''; drawer.logs = {}
    document.body.classList.add('has-overlay')
    renderDrawer(true)
    await refreshDrawer()
  }
  function closeDrawer() { drawer.task = null; document.getElementById('drawer-root').replaceChildren(); document.body.classList.remove('has-overlay') }
  async function refreshDrawer(silent = false) {
    if (!drawer.task) return
    try {
      const fresh = state.tasks.find((x) => x.id === drawer.task.id)
      if (fresh) drawer.task = fresh
      const r = await api('GET', `/tasks/${encodeURIComponent(drawer.task.id)}/runs`)
      drawer.runs = r.runs || []
      if (!drawer.expanded && drawer.runs.length) drawer.expanded = drawer.runs[0].id
      if (drawer.expanded) {
        const cur = drawer.runs.find((x) => x.id === drawer.expanded)
        if (cur && (!drawer.logs[cur.id] || cur.ok === null || cur.ok === undefined)) {
          const d = await api('GET', `/tasks/${encodeURIComponent(drawer.task.id)}/runs/${encodeURIComponent(cur.id)}`)
          drawer.logs[cur.id] = d.run
        }
      }
    } catch (e) { if (!silent) toast(errText(e), 'error') }
    renderDrawer(false)
  }
  function renderDrawer(loading) {
    const root = document.getElementById('drawer-root')
    if (!drawer.task) { root.replaceChildren(); return }
    const task = drawer.task
    const body = h('div', { class: 'drawer-body' })
    if (loading) body.append(h('div', { class: 'small muted' }, t('loading')))
    else if (!drawer.runs.length) body.append(h('div', { class: 'small muted' }, t('noRuns')))
    for (const r of drawer.runs) {
      const s = runState(r)
      const open = drawer.expanded === r.id
      const item = h('div', { class: 'run-item' + (open ? ' open' : '') })
      item.append(h('div', { class: 'head', onClick: async () => { drawer.expanded = open ? '' : r.id; renderDrawer(false); if (!open) await refreshDrawer(true) } },
        icon(open ? 'down' : 'right'),
        h('span', { class: 'badge ' + stateClass(s) }, s === 'running' ? h('span', { class: 'spinner' }) : null, t('state.' + s)),
        h('span', { class: 'small' }, fmtDate(r.started)),
        h('span', { class: 'xs muted' }, t('trigger.' + (r.trigger || 'manual')), r.dry_run ? ' · ' + t('dryRunTag') : '', r.resync ? ' · ' + t('resyncTag') : '', r.finished ? ` · ${t('duration')} ${fmtDuration(r.started, r.finished)}` : ''),
        r.message ? h('span', { class: 'small grow truncate', title: r.message }, r.message) : null))
      if (open) {
        const full = drawer.logs[r.id]
        const lines = full && full.log && full.log.length ? full.log.join('\n') : t('noLog')
        item.append(h('pre', null, lines))
      }
      body.append(item)
    }
    const head = h('div', { class: 'drawer-head' },
      h('div', { style: 'min-width:0' }, h('h2', { class: 'truncate' }, t('runsOf', { name: task.name })), dirBadge(task)),
      h('div', { class: 'btn-row' },
        task.running
          ? h('button', { class: 'btn sm danger', onClick: () => cancelRun(task) }, icon('stop'), t('cancel'))
          : [h('button', { class: 'btn sm primary', onClick: () => startRun(task, {}) }, icon('play'), t('run')),
            h('button', { class: 'btn sm', onClick: () => startRun(task, { dry_run: true }) }, icon('flask'), t('dryRun')),
            task.direction === 'bisync' ? h('button', { class: 'btn sm', onClick: () => resyncRun(task) }, icon('refresh'), t('resync')) : null,
            task.direction !== 'bisync' && task.mode === 'sync' ? h('button', { class: 'btn sm warn-text', onClick: () => forceRun(task) }, icon('zap'), t('force')) : null],
        h('button', { class: 'btn ghost icon', 'aria-label': t('close'), onClick: closeDrawer }, icon('x'))))
    root.replaceChildren(h('div', { class: 'drawer-backdrop', onMousedown: closeDrawer }), h('aside', { class: 'drawer', role: 'dialog', 'aria-modal': 'true' }, head, body))
  }

  loadCsrf().finally(load)
})()
