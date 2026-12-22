import { describe, expect, it } from 'vitest'
import { apiErrorMessage } from '@/utils/error'
import { formatGoDateTime, formatGoTime } from '@/utils/time'

describe('apiErrorMessage', () => {
  it('prefers axios response data string or error/message fields', () => {
    expect(apiErrorMessage({ response: { data: '  plain failure  ' } }, 'fallback')).toBe('plain failure')
    expect(apiErrorMessage({ response: { data: { error: 'bad input' } } }, 'fallback')).toBe('bad input')
    expect(apiErrorMessage({ response: { data: { message: 'denied' } } }, 'fallback')).toBe('denied')
  })

  it('falls back to error.message and then fallback', () => {
    expect(apiErrorMessage(new Error('network down'), 'fallback')).toBe('network down')
    expect(apiErrorMessage({ response: { data: { error: '   ' } } }, 'fallback')).toBe('fallback')
    expect(apiErrorMessage(null, 'fallback')).toBe('fallback')
  })
})

describe('formatGoDateTime / formatGoTime', () => {
  it('formats empty and Go zero timestamps as --', () => {
    expect(formatGoDateTime(undefined)).toBe('--')
    expect(formatGoDateTime('')).toBe('--')
    expect(formatGoDateTime('0001-01-01T00:00:00Z')).toBe('--')
    expect(formatGoTime('0001-01-01T00:00:00Z')).toBe('--')
  })

  it('formats valid ISO timestamps into non-empty strings', () => {
    expect(formatGoDateTime('2026-06-16T12:34:56Z')).not.toBe('--')
    expect(formatGoTime('2026-06-16T12:34:56Z')).not.toBe('--')
  })
})
