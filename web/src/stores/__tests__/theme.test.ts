import { beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { createPinia, setActivePinia } from 'pinia'

type MediaListener = (event: { matches: boolean }) => void

function createEnv(initialPrefersLight: boolean, savedTheme?: string) {
  const storage = new Map<string, string>()
  if (savedTheme !== undefined) {
    storage.set('theme', savedTheme)
  }
  const attrs = new Map<string, string>()
  let prefersLight = initialPrefersLight
  const darkListeners = new Set<MediaListener>()

  const localStorageMock = {
    getItem: (k: string) => storage.get(k) ?? null,
    setItem: (k: string, v: string) => { storage.set(k, v) },
    removeItem: (k: string) => { storage.delete(k) },
    clear: () => { storage.clear() }
  }

  const documentMock = {
    documentElement: {
      setAttribute: (k: string, v: string) => { attrs.set(k, v) },
      removeAttribute: (k: string) => { attrs.delete(k) },
      getAttribute: (k: string) => attrs.get(k) ?? null
    }
  }

  const windowMock = {
    matchMedia: (query: string) => {
      if (query === '(prefers-color-scheme: light)') {
        return {
          get matches() { return prefersLight },
          addEventListener: vi.fn(),
          removeEventListener: vi.fn()
        }
      }
      return {
        get matches() { return !prefersLight },
        addEventListener: (_type: string, cb: MediaListener) => { darkListeners.add(cb) },
        removeEventListener: (_type: string, cb: MediaListener) => { darkListeners.delete(cb) }
      }
    }
  }

  vi.stubGlobal('localStorage', localStorageMock)
  vi.stubGlobal('document', documentMock)
  vi.stubGlobal('window', windowMock)

  return {
    storage,
    attrs,
    emitSystemLight(light: boolean) {
      prefersLight = light
      for (const cb of darkListeners) {
        cb({ matches: !light })
      }
    }
  }
}

describe('useThemeStore', () => {
  beforeEach(() => {
    vi.resetModules()
    setActivePinia(createPinia())
  })

  it('defaults to system mode and follows prefers-color-scheme changes live', async () => {
    const env = createEnv(true)
    const { useThemeStore } = await import('@/stores/theme')
    const store = useThemeStore()

    expect(store.mode).toBe('system')
    expect(store.theme).toBe('light')
    expect(env.attrs.get('data-theme')).toBe('light')

    env.emitSystemLight(false)
    await nextTick()
    expect(store.theme).toBe('dark')
    expect(env.attrs.has('data-theme')).toBe(false)

    env.emitSystemLight(true)
    await nextTick()
    expect(store.theme).toBe('light')
    expect(env.attrs.get('data-theme')).toBe('light')
  })

  it('ignores OS changes when explicit mode is selected and persists to localStorage', async () => {
    const env = createEnv(false)
    const { useThemeStore } = await import('@/stores/theme')
    const store = useThemeStore()

    expect(store.theme).toBe('dark')
    store.setMode('light')
    await nextTick()
    expect(store.mode).toBe('light')
    expect(store.theme).toBe('light')
    expect(env.storage.get('theme')).toBe('light')
    expect(env.attrs.get('data-theme')).toBe('light')

    env.emitSystemLight(false)
    await nextTick()
    expect(store.theme).toBe('light')
  })

  it('preserves saved explicit dark/light preference from localStorage', async () => {
    const env = createEnv(true, 'dark')
    const { useThemeStore } = await import('@/stores/theme')
    const store = useThemeStore()

    expect(store.mode).toBe('dark')
    expect(store.theme).toBe('dark')
    expect(env.attrs.has('data-theme')).toBe(false)
  })

  it('cycles toggleTheme through system -> light -> dark -> system', async () => {
    const env = createEnv(false)
    const { useThemeStore } = await import('@/stores/theme')
    const store = useThemeStore()

    expect(store.mode).toBe('system')
    store.toggleTheme()
    expect(store.mode).toBe('light')
    store.toggleTheme()
    expect(store.mode).toBe('dark')
    store.toggleTheme()
    expect(store.mode).toBe('system')
    expect(env.storage.get('theme')).toBe('system')
  })
})
