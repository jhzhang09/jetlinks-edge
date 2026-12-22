import { defineStore } from 'pinia'
import { STORAGE_TOKEN_KEY } from '@/constants/keys'
import { login, logout as apiLogout, me, type LoginResp } from '@/api'
import { resetOperationsState } from '@/composables/useOperations'

// 简单的登录态：localStorage 中持久化 token。
export const useAuthStore = defineStore('auth', {
  state: () => ({
    token: localStorage.getItem(STORAGE_TOKEN_KEY) || '',
    user: null as null | { id: string; username: string; role: string }
  }),
  getters: {
    isLoggedIn: (s) => !!s.token,
    isAdmin: (s) => s.user?.role === 'admin'
  },
  actions: {
    async login(username: string, password: string) {
      const resp: LoginResp = await login({ username, password })
      this.token = resp.token
      this.user = resp.user
      localStorage.setItem(STORAGE_TOKEN_KEY, resp.token)
      return resp
    },
    async loadProfile() {
      if (!this.token) return
      try {
        this.user = await me()
      } catch {
        await this.logout(false)
      }
    },
    async logout(revokeServer = true) {
      const currentToken = this.token
      if (revokeServer && currentToken) {
        try {
          await apiLogout()
        } catch {
          // 即使服务端吊销请求失败也继续清理本地登录态
        }
      }
      this.token = ''
      this.user = null
      localStorage.removeItem(STORAGE_TOKEN_KEY)
      resetOperationsState()
    }
  }
})
