import { describe, expect, it } from 'vitest'
import { Puzzle, Shield, ShieldCheck, CloudUpload, Image as ImageIcon } from 'lucide-vue-next'
import { FALLBACK_ICON, iconName, isKnownIcon, pluginIcon, pluginIconNames, pluginIcons } from './pluginIcons'

const expected = [
  'puzzle', 'shield', 'shield-check', 'cloud', 'cloud-upload', 'refresh-cw', 'clock', 'hard-drive', 'database', 'folder-sync', 'bug', 'lock',
  'bell', 'activity', 'server', 'package', 'globe', 'wifi', 'camera', 'music', 'film', 'image', 'book', 'mail', 'key', 'search', 'zap', 'download',
  'archive', 'folder',
]

describe('pluginIcons whitelist', () => {
  it('contains exactly the documented names', () => {
    expect([...pluginIconNames].sort()).toEqual([...expected].sort())
  })
  it.each(expected.map((n) => [n]))('%s resolves to a component', (name) => {
    expect(isKnownIcon(name)).toBe(true)
    expect(iconName(name)).toBe(name)
    expect(pluginIcon(name)).toBe(pluginIcons[name])
    expect(pluginIcon(name)).toBeTruthy()
  })
  it('maps to the matching lucide components', () => {
    expect(pluginIcon('puzzle')).toBe(Puzzle)
    expect(pluginIcon('shield')).toBe(Shield)
    expect(pluginIcon('shield-check')).toBe(ShieldCheck)
    expect(pluginIcon('cloud-upload')).toBe(CloudUpload)
    expect(pluginIcon('image')).toBe(ImageIcon)
  })
})

describe('fallback', () => {
  it.each([['rocket'], [''], [null], [undefined], [42], ['Shield-Check!'], ['constructor'], ['__proto__'], ['toString']])('%j → puzzle', (name) => {
    expect(isKnownIcon(name)).toBe(false)
    expect(iconName(name)).toBe(FALLBACK_ICON)
    expect(pluginIcon(name)).toBe(Puzzle)
  })
  it('is tolerant to case and whitespace', () => {
    expect(iconName(' Shield ')).toBe('shield')
    expect(pluginIcon('SHIELD-CHECK')).toBe(ShieldCheck)
  })
})
