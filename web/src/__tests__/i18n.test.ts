import { describe, expect, it } from 'vitest'
import { messages, useI18n } from '@/i18n'

describe('i18n parity and lookup', () => {
  it('keeps identical key sets and non-empty values for zh and en', () => {
    const zhKeys = Object.keys(messages.zh).sort()
    const enKeys = Object.keys(messages.en).sort()
    expect(zhKeys).toEqual(enKeys)
    for (const key of zhKeys) {
      expect(messages.zh[key].trim().length, `empty zh value for ${key}`).toBeGreaterThan(0)
      expect(messages.en[key].trim().length, `empty en value for ${key}`).toBeGreaterThan(0)
    }
  })

  it('switches language and falls back to key when missing', () => {
    const i18n = useI18n()
    i18n.setLang('zh')
    expect(i18n.t('nav.users')).toBe('用户管理')
    i18n.setLang('en')
    expect(i18n.t('nav.users')).toBe('Users')
    expect(i18n.t('__nonexistent.key__')).toBe('__nonexistent.key__')
  })
})
