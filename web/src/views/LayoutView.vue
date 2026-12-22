<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { RouterView, useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useI18n } from '@/i18n'
import { useOperations } from '@/composables/useOperations'
import { useThemeStore, type ThemeMode } from '@/stores/theme'
import ChangePasswordModal from '@/components/ChangePasswordModal.vue'

const themeStore = useThemeStore()
const { t, lang, toggleLang } = useI18n()
const auth = useAuthStore()
const route = useRoute()
const router = useRouter()
const { data, criticalAlarms, enabledGroups } = useOperations(10000)
const now = ref(new Date())
const collapsed = ref(false) // 菜单栏折叠状态
let clock: number | undefined

onMounted(() => {
  if (auth.isLoggedIn) auth.loadProfile()
  clock = window.setInterval(() => { now.value = new Date() }, 1000)
})
onUnmounted(() => clock && window.clearInterval(clock))

const menuGroups = computed(() => [
  {
    label: t('nav.group_monitor'),
    items: [
      { label: t('nav.overview'), code: 'OV', path: '/dashboard' },
      { label: t('nav.topology'), code: 'TP', path: '/topology' },
      { label: t('nav.monitor'), code: 'RT', path: '/monitor' },
      { label: t('nav.alarms'), code: 'AL', path: '/alarms', count: data.value.alarms.length }
    ]
  },
  {
    label: t('nav.group_collect'),
    items: [
      { label: t('nav.connections'), code: 'CN', path: '/connections' },
      { label: t('nav.devices'), code: 'CG', path: '/groups' },
      { label: t('nav.templates'), code: 'TM', path: '/templates' },
      { label: t('nav.rules'), code: 'RL', path: '/rules' }
    ]
  },
  {
    label: t('nav.group_platform'),
    items: [
      { label: t('nav.gateway'), code: 'NB', path: '/northbound' },
      { label: t('nav.plugins'), code: 'PX', path: '/plugins' },
      ...(!auth.user || auth.isAdmin ? [
        { label: t('nav.users'), code: 'US', path: '/users' },
        { label: t('nav.audit'), code: 'AU', path: '/audit' }
      ] : [])
    ]
  }
])
const uptime = computed(() => {
  if (!data.value.startTime) return '--'
  const seconds = Math.max(0, Math.floor((Date.now() - new Date(data.value.startTime).getTime()) / 1000))
  return `${Math.floor(seconds / 86400)}${t('top.days')} ${String(Math.floor(seconds % 86400 / 3600)).padStart(2, '0')}:${String(Math.floor(seconds % 3600 / 60)).padStart(2, '0')}:${String(seconds % 60).padStart(2, '0')}`
})
const memoryText = computed(() => {
  const alloc = data.value.runtime.memoryAllocBytes
  if (!alloc) return '--'
  return `${(alloc / 1024 / 1024).toFixed(1)}MB`
})
const serverVersion = computed(() => data.value.runtime.version || '')
const themeIcon = computed(() => {
  if (themeStore.mode === 'system') return '💻'
  return themeStore.mode === 'light' ? '☀️' : '🌙'
})
const themeOptions = computed(() => [
  { label: `${themeStore.mode === 'system' ? '✓ ' : ''}💻 ${t('top.theme_system')}`, key: 'system' },
  { label: `${themeStore.mode === 'light' ? '✓ ' : ''}☀️ ${t('top.theme_light_label')}`, key: 'light' },
  { label: `${themeStore.mode === 'dark' ? '✓ ' : ''}🌙 ${t('top.theme_dark_label')}`, key: 'dark' }
])
function handleThemeSelect(key: string) {
  if (key === 'system' || key === 'light' || key === 'dark') {
    themeStore.setMode(key as ThemeMode)
  }
}
function active(path: string) { return path === '/groups' || path === '/connections' ? route.path.startsWith(path) : route.path === path }
async function logout() { await auth.logout(); router.push('/login') }

// --- 用户管理：修改密码功能 ---
const showPasswordModal = ref(false)

const dropdownOptions = computed(() => [
  { label: t('top.change_password'), key: 'password' },
  { label: t('top.logout'), key: 'logout' }
])

function handleUserAction(key: string) {
  if (key === 'logout') {
    logout()
  } else if (key === 'password') {
    showPasswordModal.value = true
  }
}
</script>

<template>
  <div class="shell">
    <aside class="sidebar" :class="{ collapsed }">
      <button class="brand" type="button" @click="router.push('/dashboard')"><span class="brand-mark">JE</span><strong>JetLinks Edge</strong></button>
      <nav class="nav">
        <div v-for="group in menuGroups" :key="group.label" class="nav-group">
          <div class="nav-group-label">{{ group.label }}</div>
          <button
            v-for="item in group.items"
            :key="item.path"
            type="button"
            :title="item.label"
            :class="{ active: active(item.path) }"
            @click="router.push(item.path)"
          >
            <span class="nav-code">{{ item.code }}</span><span class="nav-label">{{ item.label }}</span><b v-if="item.count">{{ item.count }}</b>
          </button>
        </div>
      </nav>
      <button class="collapse" type="button" :title="t('top.collapse')" @click="collapsed = !collapsed">
        {{ collapsed ? '›' : t('top.collapse') }}
      </button>
    </aside>

    <main class="workspace" :class="{ collapsed }">
      <header class="topbar">
        <div class="gateway">
          <span>{{ t('top.gateway') }}</span>
          <strong :title="data.runtime.nodeId">{{ data.runtime.nodeId }}</strong>
          <span class="gateway-status"><i></i><em>{{ t('top.running') }}</em></span>
          <span v-if="serverVersion" class="gateway-version" :title="`${t('top.version')}: ${serverVersion}`">{{ serverVersion }}</span>
        </div>
        <div class="runtime">
          <span>{{ t('top.uptime') }}<strong>{{ uptime }}</strong></span>
          <span>{{ t('top.localtime') }}<strong>{{ now.toLocaleString() }}</strong></span>
        </div>
        <div class="resources">
          <span>{{ t('top.goroutines') }}<strong>{{ data.runtime.goroutines }}</strong></span>
          <span>{{ t('top.memory') }}<strong>{{ memoryText }}</strong></span>
          <span>{{ t('top.tasks') }}<strong>{{ enabledGroups }}</strong></span>
        </div>
        <div class="account">
          <button type="button" class="alarm-btn" :title="t('top.alarms')" @click="router.push('/alarms')"><span class="alarm-btn-text">{{ t('top.alarms') }}</span> <b>{{ data.alarms.length }}</b></button>
          <n-dropdown trigger="click" :options="themeOptions" @select="handleThemeSelect">
            <button type="button" class="theme-toggle-btn" :title="t('top.theme_mode')" :aria-label="t('top.theme_mode')">
              {{ themeIcon }}
            </button>
          </n-dropdown>
          <button type="button" @click="toggleLang">{{ lang === 'zh' ? 'EN' : '中文' }}</button>
          <n-dropdown trigger="click" :options="dropdownOptions" @select="handleUserAction">
            <button type="button">{{ auth.user?.username || 'admin' }} <span style="font-size: 8px; opacity: 0.7; margin-left: 2px;">▼</span></button>
          </n-dropdown>
        </div>
      </header>
      <div class="content"><RouterView /></div>
    </main>

    <!-- 修改密码弹窗 -->
    <ChangePasswordModal v-model:show="showPasswordModal" @success="logout" />
  </div>
</template>

<style scoped>
.shell { min-height: 100vh; display: flex; background: var(--bg); }.sidebar { position: fixed; inset: 0 auto 0 0; z-index: 10; width: 204px; display: flex; flex-direction: column; border-right: 1px solid var(--line); background: #0b151e; transition: width 0.2s ease-in-out; }
.brand { height: 66px; display: flex; align-items: center; gap: 11px; padding: 0 18px; border: 0; border-bottom: 1px solid var(--line); background: transparent; color: #edf4f6; cursor: pointer; }.brand-mark { width: 32px; height: 32px; display: grid; flex: 0 0 32px; place-items: center; border: 1px solid var(--cyan); color: var(--cyan); font: 700 11px var(--mono); }.brand strong { font-size: 15px; white-space: nowrap; }
.nav { flex: 1; padding: 6px 0 12px; overflow-y: auto; }
.nav-group { padding-top: 6px; }
.nav-group + .nav-group { margin-top: 4px; border-top: 1px solid rgba(41, 64, 80, 0.35); }
.nav-group-label { padding: 6px 18px 4px; color: var(--dim); font-size: 11px; font-weight: 600; letter-spacing: 0.06em; text-transform: uppercase; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.nav button { position: relative; width: 100%; height: 42px; display: grid; grid-template-columns: 30px 1fr 24px; align-items: center; padding: 0 18px; border: 0; border-left: 3px solid transparent; background: transparent; color: #a5b5bd; font-size: 14px; font-weight: 600; text-align: left; cursor: pointer; }.nav button:hover, .nav button.active { background: #12232d; color: #e7f0f3; }.nav button.active { border-left-color: var(--cyan); color: var(--cyan); }.nav-code { color: #58717e; font: 11px var(--mono); }.nav b, .account b { display: grid; place-items: center; min-width: 20px; height: 20px; padding: 0 4px; border-radius: 10px; background: var(--red); color: white; font-size: 11px; }
.collapse { height: 50px; border: 0; border-top: 1px solid var(--line); background: transparent; color: var(--muted); text-align: left; padding-left: 22px; cursor: pointer; transition: padding 0.2s ease-in-out; }.workspace { width: calc(100% - 204px); min-height: 100vh; margin-left: 204px; transition: width 0.2s ease-in-out, margin-left 0.2s ease-in-out; }
.topbar { height: 66px; position: sticky; top: 0; z-index: 8; display: flex; align-items: center; border-bottom: 1px solid var(--line); background: rgba(7,16,25,.98); }
.gateway, .runtime, .resources, .account { min-width: 0; height: 100%; display: flex; align-items: center; border-right: 1px solid var(--line); }
.gateway { gap: 10px; padding: 0 16px; flex-shrink: 0; }
.gateway span { color: var(--muted); font-size: 12px; white-space: nowrap; flex-shrink: 0; }
.gateway strong { max-width: 160px; overflow: hidden; padding: 6px 10px; border: 1px solid var(--line-strong); border-radius: 3px; color: #dce7eb; font-size: 13px; text-overflow: ellipsis; white-space: nowrap; }
.gateway-status { display: inline-flex; align-items: center; gap: 5px; padding: 2px 8px; border-radius: 10px; background: rgba(74, 215, 162, 0.08); border: 1px solid rgba(74, 215, 162, 0.22); white-space: nowrap; flex-shrink: 0; }
.gateway-status i { width: 6px; height: 6px; border-radius: 50%; background: var(--green); }
.gateway-status em { color: var(--green); font-size: 12px; font-style: normal; font-weight: 500; white-space: nowrap; }
.gateway-version { padding: 2px 7px; border-radius: 3px; border: 1px solid var(--line-strong); font: 11px var(--mono); color: var(--muted); white-space: nowrap; flex-shrink: 0; }
.runtime { padding: 0 16px; gap: 16px; flex-shrink: 0; }
.runtime span { color: var(--muted); font-size: 11px; white-space: nowrap; display: flex; flex-direction: column; gap: 3px; }
.runtime strong { display: block; margin-top: 0; color: #d2dde1; font: 12px var(--mono); white-space: nowrap; }
.resources { justify-content: center; gap: 18px; padding: 0 16px; flex: 1; }
.resources span { color: var(--muted); font-size: 11px; white-space: nowrap; display: flex; flex-direction: column; gap: 3px; }
.resources strong { display: block; margin-top: 0; color: var(--cyan); font: 12px var(--mono); white-space: nowrap; }
.account { margin-left: auto; padding: 0 12px; border-right: 0; flex-shrink: 0; gap: 2px; }
.account button { height: 36px; padding: 0 8px; display: flex; align-items: center; gap: 6px; border: 0; background: transparent; color: #b3c1c8; font-size: 12px; cursor: pointer; white-space: nowrap; }
.theme-toggle-btn { font-size: 15px !important; transition: transform 0.2s ease; }
.theme-toggle-btn:hover { transform: scale(1.18) rotate(12deg); }
.content { padding: 18px 20px 28px; }

/* 菜单栏收起后的响应式布局 */
.sidebar.collapsed { width: 68px; }
.sidebar.collapsed .brand strong { display: none; }
.sidebar.collapsed .nav-group-label { display: none; }
.sidebar.collapsed .nav button { grid-template-columns: 1fr; padding: 0; text-align: center; }
.sidebar.collapsed .nav button .nav-label { display: none; }
.sidebar.collapsed .nav button b { position: absolute; top: 5px; right: 6px; min-width: 16px; height: 16px; font-size: 10px; }
.sidebar.collapsed .nav-code { text-align: center; }
.sidebar.collapsed .collapse { text-align: center; padding-left: 0; }
.workspace.collapsed { width: calc(100% - 68px); margin-left: 68px; }

@media (max-width: 1080px) { .runtime, .resources { display: none; } }
@media (max-width: 760px) {
  .sidebar { width: 68px; }
  .brand { padding: 0 18px; }
  .brand strong, .nav-group-label, .nav button .nav-label, .collapse { display: none; }
  .nav button { grid-template-columns: 1fr; padding: 0; text-align: center; }
  .nav button b { position: absolute; top: 5px; right: 6px; min-width: 16px; height: 16px; font-size: 10px; }
  .nav-code { text-align: center; }
  .workspace { width: calc(100% - 68px); margin-left: 68px; }
  .topbar { height: 50px; padding-right: 4px; }
  .gateway { border: 0; padding: 0 8px; }
  .gateway span:not(.gateway-status), .gateway strong { display: none; }
  .account { padding: 0 4px; gap: 0; }
  .account button { padding: 0 6px; }
  .alarm-btn-text { display: none; }
  .content { padding: 12px; }
}
</style>
