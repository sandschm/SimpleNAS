export function fmtBytes(n?: number | null, digits = 1): string {
  if (n === undefined || n === null || isNaN(n)) return '–'
  if (Math.round(n) < 1024) return `${Math.round(n)} B` // rates are fractional
  const units = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(v >= 100 ? 0 : digits)} ${units[i]}`
}

export function fmtRate(bps?: number): string {
  if (!bps || bps < 0) return '0 B/s'
  return fmtBytes(bps) + '/s'
}

export function pct(used?: number, total?: number): number {
  if (!used || !total) return 0
  return Math.min(100, Math.round((used / total) * 100))
}

export function fmtDate(ts?: number | string | null, locale = 'de'): string {
  if (!ts) return '–'
  const d = typeof ts === 'number' ? new Date(ts * (ts < 1e12 ? 1000 : 1)) : new Date(ts)
  if (isNaN(d.getTime())) return '–'
  return d.toLocaleString(locale === 'de' ? 'de-DE' : 'en-GB', { dateStyle: 'medium', timeStyle: 'short' })
}

export function fmtDuration(sec?: number, locale = 'de'): string {
  if (!sec || sec < 0) return '–'
  const d = Math.floor(sec / 86400)
  const h = Math.floor((sec % 86400) / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const parts: string[] = []
  if (d) parts.push(locale === 'de' ? `${d} T` : `${d}d`)
  if (h || d) parts.push(`${h} h`)
  parts.push(`${m} min`)
  return parts.join(' ')
}

export function copyText(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) return navigator.clipboard.writeText(text)
  const ta = document.createElement('textarea')
  ta.value = text
  document.body.appendChild(ta)
  ta.select()
  document.execCommand('copy')
  document.body.removeChild(ta)
  return Promise.resolve()
}

export function fileIcon(name: string, isDir: boolean): string {
  if (isDir) return 'folder'
  const ext = name.split('.').pop()?.toLowerCase() || ''
  if (['jpg', 'jpeg', 'png', 'gif', 'webp', 'svg', 'heic', 'bmp'].includes(ext)) return 'image'
  if (['mp4', 'mkv', 'mov', 'avi', 'webm', 'm4v'].includes(ext)) return 'video'
  if (['mp3', 'flac', 'wav', 'aac', 'ogg', 'm4a'].includes(ext)) return 'audio'
  if (['zip', 'tar', 'gz', 'xz', 'bz2', '7z', 'rar'].includes(ext)) return 'archive'
  if (['pdf', 'doc', 'docx', 'odt', 'txt', 'md', 'rtf'].includes(ext)) return 'doc'
  return 'file'
}
