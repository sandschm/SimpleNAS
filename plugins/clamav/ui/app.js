/* ClamAV plugin page: plain JS, no build step. Talks to the plugin through
   /api/v1/plugins/clamav/api (the core checks the session and CSRF token). */
(() => {
  'use strict'
  const API = '/api/v1/plugins/clamav/api'

  // ------------------------------------------------------------------ i18n
  const I18N = {
    de: {
      loading: 'Lädt…', refresh: 'Aktualisieren', scanNow: 'Jetzt prüfen', updateNow: 'Signaturen aktualisieren', cancelScan: 'Scan abbrechen',
      notInstalled: 'Die Einrichtung läuft noch oder ist fehlgeschlagen. Details stehen im Plugin-Log (Plugins → ClamAV → Log).',
      clamdDown: 'clamd läuft nicht. Freigaben mit Zugriffsschutz werden gerade nicht geprüft.', dbMissing: 'Die Virensignaturen fehlen noch. „Signaturen aktualisieren“ lädt sie herunter; danach startet clamd.',
      noProtection: 'Kein Zugriffsschutz: {problem}',
      'eng.samba': 'über das Samba-Modul', 'eng.fanotify': 'über den Kernel (fanotify)', watchedDirs: '{n} Ordner überwacht',
      scanRunning: 'Ein Scan läuft', updateRunning: 'Signaturen werden aktualisiert',
      scanner: 'Scanner', running: 'läuft', stopped: 'gestoppt', engine: 'ClamAV', signatures: 'Signaturen', sigAge: 'vor {age}', sigOld: 'veraltet: {age} alt', unknown: 'unbekannt',
      protectedShares: 'Freigaben mit Zugriffsschutz', detections24: 'Funde in 24 h', quarantineTile: 'In Quarantäne', files: 'Datei(en)',
      shares: 'Freigaben', sharesHint: 'Der Zugriffsschutz wird je Freigabe im Freigabe-Editor eingeschaltet (Abschnitt „ClamAV“). Mit der Kernel-Überwachung gilt er für jeden Zugriff eines Benutzers, nicht nur über SMB; root-Prozesse (Backups, Cloud-Sync) werden nicht aufgehalten.', openShares: 'Freigaben öffnen', noShares: 'Noch keine Freigaben.',
      name: 'Name', path: 'Pfad', onAccess: 'Zugriffsschutz', on: 'an', off: 'aus', infected: 'Infizierte Datei', scan: 'Prüfen',
      'act.quarantine': 'Quarantäne', 'act.delete': 'löschen', 'act.nothing': 'nur sperren',
      detections: 'Funde', noDetections: 'Keine Funde.', noDetectionsHint: 'Hier erscheint jede infizierte Datei, die ein Scan oder der Zugriffsschutz findet.', clearList: 'Liste leeren',
      time: 'Zeit', file: 'Datei', signature: 'Signatur', source: 'Quelle', action: 'Ergebnis', share: 'Freigabe',
      'src.scan': 'Scan', 'src.on-access': 'Zugriff',
      'res.quarantined': 'in Quarantäne', 'res.deleted': 'gelöscht', 'res.blocked': 'gesperrt, Datei liegt noch', 'res.reported': 'gemeldet, Datei liegt noch', 'res.failed': 'Quarantäne fehlgeschlagen',
      quarantine: 'Quarantäne', noQuarantine: 'Die Quarantäne ist leer.', restore: 'Wiederherstellen', delete: 'Löschen', deleteAll: 'Alle löschen', size: 'Größe', original: 'Ursprünglicher Ort',
      runs: 'Läufe', noRuns: 'Noch keine Läufe.', 'kind.scan': 'Scan', 'kind.update': 'Signatur-Update', 'trigger.manual': 'manuell', 'trigger.schedule': 'Zeitplan', duration: 'Dauer', noLog: 'Kein Protokoll.',
      'state.success': 'OK', 'state.failed': 'Fehler', 'state.running': 'Läuft',
      scanTitle: 'Virenscan starten', target: 'Ziel', allShares: 'Alle Freigaben', oneShare: 'Freigabe', folder: 'Ordner', folderHint: 'Absoluter Pfad unter einer Freigabe, einem Datenträger oder /srv, /home, /media, /mnt – z. B. /srv/homes.',
      scanActionHint: 'Funde: {action} (Einstellung „Funde bei geplanten Scans“ unten).', 'sa.quarantine': 'werden in Quarantäne verschoben', 'sa.report': 'werden nur gemeldet',
      start: 'Starten', cancel: 'Abbrechen', confirm: 'Bestätigen', close: 'Schließen',
      started: 'Gestartet.', cancelled: 'Abbruch angefordert.', restored: 'Wiederhergestellt: {path}', deleted: 'Gelöscht.', cleared: 'Liste geleert.',
      confirmRestore: '„{name}“ an den ursprünglichen Ort zurücklegen? ClamAV hat die Datei als infiziert erkannt ({sig}). Nur bei einem Fehlalarm wiederherstellen.',
      confirmDelete: '„{name}“ endgültig löschen?', confirmDeleteAll: 'Alle {n} Dateien in der Quarantäne endgültig löschen?', confirmClear: 'Die Fundliste leeren? Dateien in der Quarantäne bleiben erhalten.',
      settingsHint: 'Einstellungen (Aktion bei Funden, Dateigröße, Ausnahmen) stehen unter dieser Seite; Zeitpläne für Scans und Updates auf der Seite „Zeitpläne“.',
      'err.generic': 'Fehler', 'err.not_found': 'Nicht gefunden', 'err.running': 'Läuft bereits.', 'err.exists': 'Am ursprünglichen Ort liegt bereits eine Datei mit diesem Namen.', 'err.not_running': 'Es läuft kein Scan.', 'err.admin_required': 'Nur für Administratoren.', 'err.restore_failed': 'Wiederherstellen fehlgeschlagen',
      hours: '{n} Std.', days: '{n} Tagen', daysNom: '{n} Tage', minutes: '{n} Min.',
    },
    en: {
      loading: 'Loading…', refresh: 'Refresh', scanNow: 'Scan now', updateNow: 'Update signatures', cancelScan: 'Cancel scan',
      notInstalled: 'Setup is still running or failed. See the plugin log (Plugins → ClamAV → Log).',
      clamdDown: 'clamd is not running. Shares with on-access protection are not being checked right now.', dbMissing: 'The virus signatures are missing. “Update signatures” downloads them; clamd starts afterwards.',
      noProtection: 'No on-access protection: {problem}',
      'eng.samba': 'through the Samba module', 'eng.fanotify': 'through the kernel (fanotify)', watchedDirs: '{n} folders watched',
      scanRunning: 'A scan is running', updateRunning: 'Signatures are being updated',
      scanner: 'Scanner', running: 'running', stopped: 'stopped', engine: 'ClamAV', signatures: 'Signatures', sigAge: '{age} ago', sigOld: 'outdated: {age} old', unknown: 'unknown',
      protectedShares: 'Shares protected on access', detections24: 'Detections in 24 h', quarantineTile: 'In quarantine', files: 'file(s)',
      shares: 'Shares', sharesHint: 'On-access protection is switched on per share in the share editor (section “ClamAV”). With kernel monitoring it covers every access by a user, not only SMB; root processes (backups, cloud sync) are not held up.', openShares: 'Open shares', noShares: 'No shares yet.',
      name: 'Name', path: 'Path', onAccess: 'On-access', on: 'on', off: 'off', infected: 'Infected file', scan: 'Scan',
      'act.quarantine': 'quarantine', 'act.delete': 'delete', 'act.nothing': 'block only',
      detections: 'Detections', noDetections: 'No detections.', noDetectionsHint: 'Every infected file found by a scan or by on-access protection appears here.', clearList: 'Clear list',
      time: 'Time', file: 'File', signature: 'Signature', source: 'Source', action: 'Result', share: 'Share',
      'src.scan': 'scan', 'src.on-access': 'access',
      'res.quarantined': 'quarantined', 'res.deleted': 'deleted', 'res.blocked': 'blocked, file still there', 'res.reported': 'reported, file still there', 'res.failed': 'quarantine failed',
      quarantine: 'Quarantine', noQuarantine: 'The quarantine is empty.', restore: 'Restore', delete: 'Delete', deleteAll: 'Delete all', size: 'Size', original: 'Original location',
      runs: 'Runs', noRuns: 'No runs yet.', 'kind.scan': 'Scan', 'kind.update': 'Signature update', 'trigger.manual': 'manual', 'trigger.schedule': 'schedule', duration: 'Duration', noLog: 'No log.',
      'state.success': 'OK', 'state.failed': 'Failed', 'state.running': 'Running',
      scanTitle: 'Start a virus scan', target: 'Target', allShares: 'All shares', oneShare: 'Share', folder: 'Folder', folderHint: 'Absolute path below a share, a drive or /srv, /home, /media, /mnt – e.g. /srv/homes.',
      scanActionHint: 'Findings {action} (setting “Findings of scheduled scans” below).', 'sa.quarantine': 'are moved to quarantine', 'sa.report': 'are only reported',
      start: 'Start', cancel: 'Cancel', confirm: 'Confirm', close: 'Close',
      started: 'Started.', cancelled: 'Cancellation requested.', restored: 'Restored: {path}', deleted: 'Deleted.', cleared: 'List cleared.',
      confirmRestore: 'Put “{name}” back to its original location? ClamAV detected it as infected ({sig}). Restore only if this is a false positive.',
      confirmDelete: 'Delete “{name}” for good?', confirmDeleteAll: 'Delete all {n} quarantined files for good?', confirmClear: 'Clear the detection list? Quarantined files stay.',
      settingsHint: 'Settings (action on findings, file size, exclusions) are below this page; schedules for scans and updates are on the “Schedules” page.',
      'err.generic': 'Error', 'err.not_found': 'Not found', 'err.running': 'Already running.', 'err.exists': 'A file with this name exists at the original location.', 'err.not_running': 'No scan is running.', 'err.admin_required': 'Administrators only.', 'err.restore_failed': 'Restore failed',
      hours: '{n} h', days: '{n} days', daysNom: '{n} days', minutes: '{n} min',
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
      new MutationObserver(() => {
        syncTheme()
        const l = detectLocale()
        if (l !== locale) { locale = l; document.documentElement.lang = l; renderApp() }
      }).observe(window.parent.document.documentElement, { attributes: true, attributeFilter: ['data-theme', 'lang'] })
    }
  } catch { /* fine */ }

  // ------------------------------------------------------------------- api
  class ApiError extends Error {
    constructor(status, code, message, field) { super(message); this.status = status; this.code = code; this.field = field }
  }
  // The core protects writes with a CSRF token tied to the session.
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
      if (known && e.code === 'restore_failed') return known + ': ' + e.message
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
      else if (k === 'checked' || k === 'disabled' || k === 'selected') el[k] = v
      else el.setAttribute(k, v === true ? '' : v)
    }
    for (const c of children.flat()) {
      if (c === null || c === undefined || c === false) continue
      el.append(c instanceof Node ? c : document.createTextNode(String(c)))
    }
    return el
  }
  const ICONS = {
    shield: '<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/><path d="m9 12 2 2 4-4"/>',
    shieldOff: '<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/><path d="m14.5 9.5-5 5"/><path d="m9.5 9.5 5 5"/>',
    db: '<ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M3 5V19A9 3 0 0 0 21 19V5"/><path d="M3 12A9 3 0 0 0 21 12"/>',
    bug: '<path d="m8 2 1.88 1.88"/><path d="M14.12 3.88 16 2"/><path d="M9 7.13v-1a3.003 3.003 0 1 1 6 0v1"/><path d="M12 20c-3.3 0-6-2.7-6-6v-3a4 4 0 0 1 4-4h4a4 4 0 0 1 4 4v3c0 3.3-2.7 6-6 6"/><path d="M12 20v-9"/><path d="M6.53 9C4.6 8.8 3 7.1 3 5"/><path d="M6 13H2"/><path d="M3 21c0-2.1 1.7-3.9 3.8-4"/><path d="M20.97 5c0 2.1-1.6 3.8-3.5 4"/><path d="M22 13h-4"/><path d="M17.2 17c2.1.1 3.8 1.9 3.8 4"/>',
    lock: '<rect width="18" height="11" x="3" y="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>',
    folder: '<path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>',
    refresh: '<path d="M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"/><path d="M8 16H3v5"/>',
    play: '<polygon points="6 3 20 12 6 21 6 3"/>',
    stop: '<rect x="5" y="5" width="14" height="14" rx="2"/>',
    download: '<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" x2="12" y1="15" y2="3"/>',
    history: '<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/><path d="M12 7v5l4 2"/>',
    undo: '<path d="M3 7v6h6"/><path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"/>',
    trash: '<path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/>',
    check: '<path d="M20 6 9 17l-5-5"/>',
    alert: '<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/><path d="M12 9v4"/><path d="M12 17h.01"/>',
    x: '<path d="M18 6 6 18"/><path d="m6 6 12 12"/>',
    down: '<path d="m6 9 6 6 6-6"/>',
    right: '<path d="m9 18 6-6-6-6"/>',
    info: '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/>',
    link: '<path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>',
  }
  const icon = (name, size = 16) => h('span', { class: 'ico', html: `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" style="vertical-align:-3px">${ICONS[name] || ''}</svg>` })

  const fmtDate = (iso) => { if (!iso) return ''; const d = new Date(iso); return isNaN(d) ? iso : d.toLocaleString(locale === 'de' ? 'de-DE' : 'en-GB', { dateStyle: 'medium', timeStyle: 'short' }) }
  const fmtDuration = (a, b) => { if (!a || !b) return ''; const s = Math.max(0, Math.round((Date.parse(b) - Date.parse(a)) / 1000)); return s < 60 ? s + ' s' : s < 3600 ? Math.floor(s / 60) + ' min ' + (s % 60) + ' s' : Math.floor(s / 3600) + ' h ' + Math.floor((s % 3600) / 60) + ' min' }
  const fmtBytes = (n) => { if (n === undefined || n === null) return ''; const u = ['B', 'KiB', 'MiB', 'GiB', 'TiB']; let i = 0; let f = Number(n); while (f >= 1024 && i < u.length - 1) { f /= 1024; i++ } return (i ? f.toFixed(1) : f) + ' ' + u[i] }
  const fmtAge = (hours, nominative) => hours < 1 ? t('minutes', { n: '< 60' }) : hours < 48 ? t('hours', { n: hours }) : t(nominative ? 'daysNom' : 'days', { n: Math.floor(hours / 24) })
  const runState = (r) => !r ? 'none' : r.ok === null || r.ok === undefined ? 'running' : r.ok ? 'success' : 'failed'
  const stateClass = (s) => s === 'success' ? 'success' : s === 'failed' ? 'danger' : s === 'running' ? 'accent' : ''
  const resClass = (a) => a === 'quarantined' || a === 'deleted' ? 'success' : a === 'failed' ? 'danger' : 'warn'

  function toast(msg, kind = 'info') {
    const el = h('div', { class: 'toast ' + kind }, msg)
    document.getElementById('toasts').append(el)
    setTimeout(() => el.remove(), kind === 'error' ? 7000 : 3500)
  }

  // ----------------------------------------------------------------- state
  const state = { status: null, detections: [], quarantine: [], runs: [], loaded: false, error: '', expanded: '', logs: {} }
  let timer = null
  const busy = () => !!state.status && (state.status.scan_running || state.status.update_running || !state.status.installed)

  async function load(silent = false) {
    try {
      const [status, det, quar, runs] = await Promise.all([api('GET', '/status'), api('GET', '/detections?limit=100'), api('GET', '/quarantine'), api('GET', '/runs')])
      state.status = status
      state.detections = det.detections || []
      state.quarantine = quar.items || []
      state.runs = runs.runs || []
      state.error = ''
      if (state.expanded) {
        const cur = state.runs.find((r) => r.id === state.expanded)
        if (cur && (!state.logs[cur.id] || runState(cur) === 'running' || runState(state.logs[cur.id]) === 'running')) {
          try { state.logs[cur.id] = (await api('GET', '/runs/' + encodeURIComponent(cur.id))).run } catch { /* next round */ }
        }
      }
    } catch (e) {
      state.error = errText(e)
      if (!silent) toast(state.error, 'error')
    } finally {
      state.loaded = true
    }
    renderApp()
    if (timer) clearTimeout(timer)
    timer = setTimeout(() => load(true), busy() ? 3000 : 20000)
  }

  // ---------------------------------------------------------------- render
  function tile(kind, ico, value, label) {
    return h('div', { class: 'tile ' + kind }, h('div', { class: 'ico-box' }, icon(ico, 20)), h('div', { style: 'min-width:0' }, h('div', { class: 'val truncate', title: String(value) }, value), h('div', { class: 'lbl' }, label)))
  }

  function renderApp() {
    const app = document.getElementById('app')
    const scrolls = [...app.querySelectorAll('.card.pad-0')].map((c) => c.scrollLeft)
    app.replaceChildren()
    queueMicrotask(() => app.querySelectorAll('.card.pad-0').forEach((c, i) => { if (scrolls[i]) c.scrollLeft = scrolls[i] }))
    if (!state.loaded) { app.append(h('div', { class: 'small muted' }, t('loading'))); return }
    if (state.error && !state.status) { app.append(h('div', { class: 'alert danger' }, icon('alert'), h('span', null, state.error))); return }
    const st = state.status
    const clamd = st.clamd || {}
    const shares = st.shares || []
    const oa = st.on_access || {}
    const protectedN = shares.filter((s) => s.on_access).length

    app.append(h('div', { class: 'flex between wrap' },
      h('div', { class: 'status-strip' },
        st.scan_running ? h('span', { class: 'badge accent' }, h('span', { class: 'spinner' }), ' ', t('scanRunning')) : null,
        st.update_running ? h('span', { class: 'badge accent' }, h('span', { class: 'spinner' }), ' ', t('updateRunning')) : null),
      h('div', { class: 'btn-row' },
        h('button', { class: 'btn sm', title: t('refresh'), onClick: () => load() }, icon('refresh')),
        h('button', { class: 'btn sm', disabled: !st.installed || st.update_running, onClick: startUpdate }, icon('download'), t('updateNow')),
        st.scan_running
          ? h('button', { class: 'btn sm danger', onClick: cancelScan }, icon('stop'), t('cancelScan'))
          : h('button', { class: 'btn sm primary', disabled: !st.installed || !clamd.running, onClick: () => openScanDialog('') }, icon('play'), t('scanNow')))))

    if (!st.installed) app.append(h('div', { class: 'alert warn' }, icon('alert'), h('span', null, t('notInstalled'))))
    else if (!clamd.running) app.append(h('div', { class: 'alert ' + (protectedN ? 'danger' : 'warn') }, icon('alert'), h('span', null, st.db_present ? t('clamdDown') : t('dbMissing'))))
    else if (protectedN && !oa.working) app.append(h('div', { class: 'alert danger' }, icon('alert'), h('span', null, t('noProtection', { problem: oa.problem || '' }))))

    const age = st.db_age_hours
    const old = age !== undefined && age > (st.settings.max_db_age_days || 3) * 24
    app.append(h('div', { class: 'tiles' },
      tile(clamd.running ? 'success' : 'danger', clamd.running ? 'shield' : 'shieldOff', clamd.running ? t('running') : t('stopped'), clamd.engine ? `${t('engine')} ${clamd.engine}` : t('scanner')),
      tile(!clamd.db_version ? 'warn' : old ? 'warn' : 'success', 'db', clamd.db_version ? String(clamd.db_version) : t('unknown'),
        `${t('signatures')}${age !== undefined ? ' · ' + (old ? t('sigOld', { age: fmtAge(age, true) }) : t('sigAge', { age: fmtAge(age, false) })) : ''}`),
      tile(!protectedN ? '' : oa.working ? 'success' : 'danger', 'lock', `${protectedN} / ${shares.length}`,
        `${t('protectedShares')} ${t('eng.' + (oa.engine || 'samba'))}${oa.engine === 'fanotify' && oa.watched_dirs ? ' · ' + t('watchedDirs', { n: oa.watched_dirs }) : ''}`),
      tile(st.detections_24h ? 'warn' : 'success', 'bug', String(st.detections_24h || 0), t('detections24')),
      tile(st.quarantine ? 'warn' : '', 'folder', `${st.quarantine || 0} ${t('files')}`, t('quarantineTile'))))

    app.append(renderShares(shares, clamd, oa), renderDetections(), renderQuarantine(), renderRuns())
    app.append(h('p', { class: 'xs muted' }, icon('info', 12), ' ', t('settingsHint')))
  }

  function renderShares(shares, clamd, oa) {
    const card = h('div', { class: 'card pad-0' })
    card.append(h('div', { class: 'card-head' }, h('h2', null, icon('lock', 18), t('shares')),
      h('a', { class: 'btn sm ghost', href: '/shares', target: '_top' }, icon('link'), t('openShares'))))
    if (!shares.length) { card.append(h('div', { class: 'empty' }, h('div', null, t('noShares')), h('div', { class: 'small mt-1' }, t('sharesHint')))); return card }
    const tbody = h('tbody')
    for (const s of shares) {
      tbody.append(h('tr', null,
        h('td', null, h('div', { class: 'bold' }, s.name), h('div', { class: 'path' }, s.path)),
        h('td', null, s.on_access ? h('span', { class: 'badge ' + (oa.working ? 'success' : 'danger'), title: oa.problem || '' }, icon(oa.working ? 'check' : 'alert', 12), t('on')) : h('span', { class: 'badge' }, t('off'))),
        h('td', { class: 'small' }, s.on_access ? t('act.' + (s.infected_action || 'quarantine')) : '–'),
        h('td', { class: 'actions' }, h('button', { class: 'btn sm', disabled: !clamd.running || state.status.scan_running || !s.enabled, onClick: () => startScan({ share_id: s.id }) }, icon('play'), t('scan')))))
    }
    card.append(h('table', { class: 'tbl' }, h('thead', null, h('tr', null, h('th', null, t('name')), h('th', null, t('onAccess')), h('th', null, t('infected')), h('th'))), tbody))
    card.append(h('p', { class: 'xs muted', style: 'padding: 0 1rem 0.8rem' }, t('sharesHint')))
    return card
  }

  function renderDetections() {
    const card = h('div', { class: 'card pad-0' })
    card.append(h('div', { class: 'card-head' }, h('h2', null, icon('bug', 18), t('detections')),
      state.detections.length ? h('button', { class: 'btn sm ghost', onClick: clearDetections }, icon('trash'), t('clearList')) : h('span', { class: 'badge' }, '0')))
    if (!state.detections.length) { card.append(h('div', { class: 'empty' }, icon('shield', 28), h('div', null, t('noDetections')), h('div', { class: 'small mt-1' }, t('noDetectionsHint')))); return card }
    const tbody = h('tbody')
    for (const d of state.detections) {
      tbody.append(h('tr', null,
        h('td', { class: 'small nowrap' }, fmtDate(d.time)),
        h('td', { style: 'max-width: 420px' }, h('div', { class: 'path' }, d.path), d.share ? h('div', { class: 'xs muted' }, `${t('share')}: ${d.share}`) : null),
        h('td', { class: 'small mono nowrap' }, d.signature),
        h('td', null, h('span', { class: 'badge' }, t('src.' + d.source))),
        h('td', null, h('span', { class: 'badge ' + resClass(d.action), title: d.detail || '' }, t('res.' + d.action)))))
    }
    card.append(h('table', { class: 'tbl', style: 'min-width: 820px' }, h('thead', null, h('tr', null, h('th', null, t('time')), h('th', null, t('file')), h('th', null, t('signature')), h('th', null, t('source')), h('th', null, t('action')))), tbody))
    return card
  }

  function renderQuarantine() {
    const card = h('div', { class: 'card pad-0' })
    card.append(h('div', { class: 'card-head' }, h('h2', null, icon('folder', 18), t('quarantine')),
      state.quarantine.length ? h('button', { class: 'btn sm ghost danger-text', onClick: deleteAll }, icon('trash'), t('deleteAll')) : h('span', { class: 'badge' }, '0')))
    if (!state.quarantine.length) { card.append(h('div', { class: 'empty' }, h('div', null, t('noQuarantine')))); return card }
    const tbody = h('tbody')
    for (const q of state.quarantine) {
      tbody.append(h('tr', null,
        h('td', { class: 'small nowrap' }, fmtDate(q.time)),
        h('td', { style: 'max-width: 420px' }, h('div', { class: 'bold' }, q.name), h('div', { class: 'path' }, q.original_path), q.share ? h('div', { class: 'xs muted' }, `${t('share')}: ${q.share}`) : null),
        h('td', { class: 'small mono nowrap' }, q.signature || '–'),
        h('td', { class: 'small nowrap' }, fmtBytes(q.size)),
        h('td', null, h('span', { class: 'badge' }, t('src.' + q.source))),
        h('td', { class: 'actions' },
          h('button', { class: 'btn sm icon ghost', title: t('restore'), onClick: () => restoreItem(q) }, icon('undo')),
          h('button', { class: 'btn sm icon ghost danger-text', title: t('delete'), onClick: () => deleteItem(q) }, icon('trash')))))
    }
    card.append(h('table', { class: 'tbl', style: 'min-width: 860px' }, h('thead', null, h('tr', null, h('th', null, t('time')), h('th', null, t('file')), h('th', null, t('signature')), h('th', null, t('size')), h('th', null, t('source')), h('th'))), tbody))
    return card
  }

  function renderRuns() {
    const card = h('div', { class: 'card' })
    card.append(h('div', { class: 'card-head' }, h('h2', null, icon('history', 18), t('runs')), h('span', { class: 'badge' }, state.runs.length)))
    if (!state.runs.length) { card.append(h('div', { class: 'small muted' }, t('noRuns'))); return card }
    for (const r of state.runs) {
      const s = runState(r)
      const open = state.expanded === r.id
      const item = h('div', { class: 'run-item' + (open ? ' open' : '') })
      item.append(h('div', { class: 'head', onClick: () => toggleRun(r, open) },
        icon(open ? 'down' : 'right'),
        h('span', { class: 'badge ' + stateClass(s) }, s === 'running' ? h('span', { class: 'spinner' }) : null, t('state.' + s)),
        h('span', { class: 'small bold' }, t('kind.' + r.kind)),
        h('span', { class: 'small' }, fmtDate(r.started)),
        h('span', { class: 'xs muted' }, t('trigger.' + (r.trigger || 'manual')), r.target ? ' · ' + r.target : '', r.finished ? ` · ${t('duration')} ${fmtDuration(r.started, r.finished)}` : ''),
        r.message ? h('span', { class: 'small grow truncate', title: r.message }, r.message) : null))
      if (open) {
        const full = state.logs[r.id]
        item.append(h('pre', null, full && full.log && full.log.length ? full.log.join('\n') : t('noLog')))
      }
      card.append(item)
    }
    return card
  }

  // --------------------------------------------------------------- actions
  async function toggleRun(r, open) {
    state.expanded = open ? '' : r.id
    renderApp()
    if (!open) {
      try { state.logs[r.id] = (await api('GET', '/runs/' + encodeURIComponent(r.id))).run; renderApp() } catch (e) { toast(errText(e), 'error') }
    }
  }
  async function startScan(body) {
    try { const r = await api('POST', '/scan', body); state.expanded = r.run.id; toast(t('started'), 'success'); await load(true); return true } catch (e) { if (!(e instanceof ApiError && e.field)) toast(errText(e), 'error'); throw e }
  }
  async function startUpdate() {
    try { const r = await api('POST', '/update'); state.expanded = r.run.id; toast(t('started'), 'success'); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function cancelScan() {
    try { await api('POST', '/scan/cancel'); toast(t('cancelled')); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function restoreItem(q) {
    if (!(await confirmDialog(t('confirmRestore', { name: q.name, sig: q.signature || '?' }), true))) return
    try { const r = await api('POST', `/quarantine/${encodeURIComponent(q.id)}/restore`); toast(t('restored', { path: r.restored }), 'success'); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function deleteItem(q) {
    if (!(await confirmDialog(t('confirmDelete', { name: q.name }), true))) return
    try { await api('DELETE', `/quarantine/${encodeURIComponent(q.id)}`); toast(t('deleted'), 'success'); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function deleteAll() {
    if (!(await confirmDialog(t('confirmDeleteAll', { n: state.quarantine.length }), true))) return
    try { await api('DELETE', '/quarantine'); toast(t('deleted'), 'success'); await load(true) } catch (e) { toast(errText(e), 'error') }
  }
  async function clearDetections() {
    if (!(await confirmDialog(t('confirmClear'), false))) return
    try { await api('DELETE', '/detections'); toast(t('cleared'), 'success'); await load(true) } catch (e) { toast(errText(e), 'error') }
  }

  // ----------------------------------------------------------------- modal
  function modal(title, body, footer, size = '') {
    const root = document.getElementById('modal-root')
    const close = () => { root.replaceChildren(); document.body.classList.remove('has-overlay'); document.removeEventListener('keydown', onKey) }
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

  function openScanDialog() {
    const shares = (state.status.shares || []).filter((s) => s.enabled)
    const form = h('form', { novalidate: true })
    const target = h('select', null, h('option', { value: 'all' }, t('allShares')), shares.length ? h('option', { value: 'share' }, t('oneShare')) : null, h('option', { value: 'path' }, t('folder')))
    const share = h('select', null, shares.map((s) => h('option', { value: s.id }, `${s.name} (${s.path})`)))
    const path = h('input', { type: 'text', placeholder: '/srv/homes' })
    const shareField = h('div', { class: 'field hidden', 'data-field': 'share' }, h('label', null, t('oneShare')), share)
    const pathField = h('div', { class: 'field hidden', 'data-field': 'path' }, h('label', null, t('folder')), path, h('span', { class: 'hint' }, t('folderHint')))
    target.addEventListener('change', () => { shareField.classList.toggle('hidden', target.value !== 'share'); pathField.classList.toggle('hidden', target.value !== 'path') })
    form.append(h('div', { class: 'form-grid' }, h('div', { class: 'field span-2' }, h('label', null, t('target')), target), h('div', { class: 'span-2' }, shareField, pathField)),
      h('p', { class: 'small muted mt-2' }, t('scanActionHint', { action: t('sa.' + (state.status.settings.scan_action || 'quarantine')) })))
    const startBtn = h('button', { class: 'btn primary', type: 'button', onClick: () => form.requestSubmit() }, icon('play'), t('start'))
    form.addEventListener('submit', async (e) => {
      e.preventDefault()
      const old = pathField.querySelector('.hint.err'); if (old) old.remove()
      pathField.classList.remove('has-error')
      const body = target.value === 'share' ? { share_id: share.value } : target.value === 'path' ? { path: path.value.trim() } : {}
      if (target.value === 'path' && !body.path) { path.focus(); return }
      startBtn.disabled = true
      try { await startScan(body); close() } catch (err) {
        if (err instanceof ApiError && err.field === 'path') { pathField.classList.add('has-error'); pathField.append(h('span', { class: 'hint err' }, err.message)) }
      } finally { startBtn.disabled = false }
    })
    const close = modal(t('scanTitle'), form, [h('button', { class: 'btn', type: 'button', onClick: () => close() }, t('cancel')), startBtn], 'sm')
  }

  loadCsrf().finally(load)
})()
