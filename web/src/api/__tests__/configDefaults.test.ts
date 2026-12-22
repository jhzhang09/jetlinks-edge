import { describe, expect, it } from 'vitest'
import { configDefaults, type ConfigField } from '@/api'

describe('configDefaults', () => {
  const schema: ConfigField[] = [
    { key: 'host', label: 'Host', type: 'text', defaultValue: '127.0.0.1' },
    { key: 'port', label: 'Port', type: 'number', defaultValue: 502 },
    { key: 'tls', label: 'TLS', type: 'boolean', defaultValue: false },
    { key: 'note', label: 'Note', type: 'text' }
  ]

  it('fills missing fields from schema defaults without clobbering existing values', () => {
    const result = configDefaults(schema, { host: '10.0.0.1', port: 0 })
    expect(result).toEqual({ host: '10.0.0.1', port: 0, tls: false })
  })

  it('returns a shallow copy without mutating the input object', () => {
    const input = { host: '10.0.0.2' }
    const result = configDefaults(schema, input)
    expect(result).not.toBe(input)
    expect(input).toEqual({ host: '10.0.0.2' })
  })
})
