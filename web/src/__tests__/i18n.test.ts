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

  it('localizes official plugin descriptions and falls back for custom plugins', () => {
    const i18n = useI18n()
    i18n.setLang('zh')
    expect(i18n.pluginDesc({ type: 'modbus-tcp', description: 'raw' })).toBe('通过 Modbus TCP 周期采集和写入设备点位')
    expect(i18n.pluginDesc({ type: 'http-poller', description: 'Legacy English manifest text' })).toBe('通过 HTTP/REST 轮询 JSON 接口，支持 JSONPath 提取、认证及写回')
    i18n.setLang('en')
    expect(i18n.pluginDesc({ type: 'modbus-tcp', description: 'raw' })).toBe('Poll and write device tags over Modbus TCP')
    expect(i18n.pluginDesc({ type: 'http-poller', description: 'Legacy English manifest text' })).toBe('Poll HTTP/REST JSON endpoints with JSONPath extraction, auth, and write-back')
    expect(i18n.pluginDesc({ type: 'custom-vendor', description: 'Custom driver' })).toBe('Custom driver')
    expect(i18n.pluginDesc(null)).toBe('')
    expect(i18n.pluginDesc({ type: 'custom-empty', description: '  ' })).toBe('')
  })
})
