import { defineStore } from 'pinia'
import { computed, onScopeDispose, ref, watch } from 'vue'

export type ThemeMode = 'system' | 'light' | 'dark'
export type ResolvedTheme = 'dark' | 'light'

const STORAGE_KEY = 'theme'

function readInitialMode(): ThemeMode {
  if (typeof localStorage === 'undefined') return 'system'
  const saved = localStorage.getItem(STORAGE_KEY)
  if (saved === 'system' || saved === 'light' || saved === 'dark') {
    return saved
  }
  return 'system'
}

function detectSystemTheme(): ResolvedTheme {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
    return 'dark'
  }
  return window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
}

function applyDocumentTheme(resolved: ResolvedTheme) {
  if (typeof document === 'undefined' || !document.documentElement) return
  if (resolved === 'light') {
    document.documentElement.setAttribute('data-theme', 'light')
  } else {
    document.documentElement.removeAttribute('data-theme')
  }
}

/**
 * 全局主题 Store
 * 支持跟随系统 (system)、白天模式 (light) 与夜间模式 (dark)
 */
export const useThemeStore = defineStore('theme', () => {
  const mode = ref<ThemeMode>(readInitialMode())
  const systemTheme = ref<ResolvedTheme>(detectSystemTheme())

  const theme = computed<ResolvedTheme>(() => (mode.value === 'system' ? systemTheme.value : mode.value))

  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    const media = window.matchMedia('(prefers-color-scheme: dark)')
    const onChange = (event: MediaQueryListEvent) => {
      systemTheme.value = event.matches ? 'dark' : 'light'
    }
    if (typeof media.addEventListener === 'function') {
      media.addEventListener('change', onChange)
      onScopeDispose(() => {
        media.removeEventListener('change', onChange)
      })
    } else if (typeof media.addListener === 'function') {
      media.addListener(onChange)
      onScopeDispose(() => {
        media.removeListener(onChange)
      })
    }
  }

  watch(theme, (resolved) => {
    applyDocumentTheme(resolved)
  }, { immediate: true })

  function setMode(next: ThemeMode) {
    mode.value = next
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(STORAGE_KEY, next)
    }
  }

  function toggleTheme() {
    if (mode.value === 'system') {
      setMode('light')
    } else if (mode.value === 'light') {
      setMode('dark')
    } else {
      setMode('system')
    }
  }

  return {
    mode,
    theme,
    setMode,
    toggleTheme
  }
})
