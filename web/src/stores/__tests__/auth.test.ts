import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'

const apiMocks = vi.hoisted(() => ({
  login: vi.fn(),
  logout: vi.fn(),
  me: vi.fn(),
  resetOperationsState: vi.fn()
}))

vi.mock('@/api', () => ({
  login: apiMocks.login,
  logout: apiMocks.logout,
  me: apiMocks.me
}))

vi.mock('@/composables/useOperations', () => ({
  resetOperationsState: apiMocks.resetOperationsState
}))

function installMemoryLocalStorage() {
  const store = new Map<string, string>()
  const mock = {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => { store.set(k, v) },
    removeItem: (k: string) => { store.delete(k) },
    clear: () => { store.clear() }
  }
  vi.stubGlobal('localStorage', mock)
  return store
}

describe('useAuthStore', () => {
  let backing: Map<string, string>

  beforeEach(() => {
    vi.clearAllMocks()
    backing = installMemoryLocalStorage()
    setActivePinia(createPinia())
  })

  it('tracks login state and distinguishes admin vs viewer', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()

    apiMocks.login.mockResolvedValueOnce({
      token: 'tok-admin',
      user: { id: 'u1', username: 'admin', role: 'admin' },
      ttlSec: 3600
    })
    await auth.login('admin', 'secret123')
    expect(auth.isLoggedIn).toBe(true)
    expect(auth.isAdmin).toBe(true)
    expect(backing.size).toBe(1)

    apiMocks.login.mockResolvedValueOnce({
      token: 'tok-viewer',
      user: { id: 'u2', username: 'obs', role: 'viewer' },
      ttlSec: 3600
    })
    await auth.login('obs', 'secret123')
    expect(auth.isAdmin).toBe(false)
  })

  it('calls server logout and still clears local state if revocation fails', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()
    auth.token = 'tok-1'
    auth.user = { id: 'u1', username: 'admin', role: 'admin' }
    backing.set('token', 'tok-1')

    apiMocks.logout.mockRejectedValueOnce(new Error('offline'))
    await auth.logout()

    expect(apiMocks.logout).toHaveBeenCalledTimes(1)
    expect(auth.token).toBe('')
    expect(auth.user).toBeNull()
    expect(auth.isLoggedIn).toBe(false)
    expect(apiMocks.resetOperationsState).toHaveBeenCalledTimes(1)
  })

  it('clears state without calling server logout when loadProfile fails', async () => {
    const { useAuthStore } = await import('@/stores/auth')
    const auth = useAuthStore()
    auth.token = 'expired-tok'

    apiMocks.me.mockRejectedValueOnce(new Error('401'))
    await auth.loadProfile()

    expect(apiMocks.logout).not.toHaveBeenCalled()
    expect(auth.token).toBe('')
    expect(auth.isLoggedIn).toBe(false)
  })
})
