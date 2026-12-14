import { describe, expect, it } from 'vitest'
import { fmtBytes, fmtRate } from './utils'

describe('fmtBytes', () => {
  it.each([
    [0, '0 B'], [512, '512 B'], [978.2976321310417, '978 B'], [1023.6, '1.0 KiB'], [1024, '1.0 KiB'], [1536, '1.5 KiB'],
    [13.7e6, '13.1 MiB'], [214e6, '204 MiB'], [1.1e9, '1.0 GiB'],
  ])('%s → %s', (n, want) => {
    expect(fmtBytes(n)).toBe(want)
  })
  it('has a dash for missing values', () => {
    expect(fmtBytes(undefined)).toBe('–')
    expect(fmtBytes(null)).toBe('–')
    expect(fmtBytes(NaN)).toBe('–')
  })
})

describe('fmtRate', () => {
  it('rounds fractional byte rates', () => {
    expect(fmtRate(978.2976321310417)).toBe('978 B/s')
    expect(fmtRate(0)).toBe('0 B/s')
    expect(fmtRate(-3)).toBe('0 B/s')
    expect(fmtRate(2048)).toBe('2.0 KiB/s')
  })
})
