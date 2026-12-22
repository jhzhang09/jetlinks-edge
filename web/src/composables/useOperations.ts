import { computed, onMounted, onUnmounted, ref } from 'vue'
import { operations, reloadGroup, reloadNorthApp, testConnection, type OperationsView } from '@/api'
import { apiErrorMessage } from '@/utils/error'

function createEmptyView(): OperationsView {
  return {
    generatedAt: '',
    startTime: '',
    runtime: {
      version: '',
      nodeId: 'jetlinks-edge',
      goroutines: 0,
      memoryAllocBytes: 0,
      memorySysBytes: 0,
      memoryUsedPercent: 0,
      uptimeSeconds: 0
    },
    connections: [],
    groups: [],
    northApps: [],
    driverPlugins: [],
    northPlugins: [],
    alarms: [],
    recentValues: []
  }
}

// 模块级全局共享状态，避免切换页面或多实例重挂载时历史记录丢失
const globalData = ref<OperationsView>(createEmptyView())
const globalLoading = ref(false)
const globalError = ref('')
const globalHistory = ref<{ healthy: number[]; warning: number[]; critical: number[]; timestamps: string[] }>({ healthy: [], warning: [], critical: [], timestamps: [] })

// 按活跃实例取最小轮询间隔，保证如拓扑页(3s)不会被动锁定在 LayoutView 的 10s
const instanceIntervals = new Map<symbol, number>()
let currentInterval = 0
let globalTimer: number | undefined

function isAlarmForGroup(a: any, groupId: string): boolean {
  if (!a || !groupId) return false
  if (a.sourceType === 'group') return a.sourceId === groupId
  if (a.sourceType === 'tag') {
    if (typeof a.sourceId === 'string' && (a.sourceId === groupId || a.sourceId.startsWith(groupId + ':'))) {
      return true
    }
    if (typeof a.route === 'string' && (a.route === '/groups/' + groupId || a.route.startsWith('/groups/' + groupId + '?'))) {
      return true
    }
  }
  return false
}

export function resetOperationsState() {
  globalData.value = createEmptyView()
  globalError.value = ''
  globalHistory.value = { healthy: [], warning: [], critical: [], timestamps: [] }
}

export function useOperations(refreshInterval = 5000) {
  const instanceKey = Symbol('useOperations')
  const data = globalData
  const loading = globalLoading
  const error = globalError
  const history = globalHistory

  const connectedConnections = computed(() => data.value.connections.filter(item => item.connected).length)
  const enabledConnections = computed(() => data.value.connections.filter(item => item.enabled).length)
  const connectedGroups = computed(() => data.value.groups.filter(item => item.connected).length)
  const enabledGroups = computed(() => data.value.groups.filter(item => item.enabled).length)
  const connectedNorth = computed(() => data.value.northApps.filter(item => item.connected).length)
  const enabledNorth = computed(() => data.value.northApps.filter(item => item.enabled).length)
  const criticalAlarms = computed(() => data.value.alarms.filter(item => item.severity === 'critical').length)

  // 按组件状态计算边缘节点健康度：北向应用关联北向告警，采集组精确关联自身及下属点位告警。
  const overallHealth = computed(() => {
    const total = data.value.groups.filter(g => g.enabled).length + data.value.northApps.filter(n => n.enabled).length
    if (!total) return 100

    let healthyCount = 0

    for (const app of data.value.northApps.filter(n => n.enabled)) {
      if (!app.connected) continue
      const hasAlarms = data.value.alarms.some(a => a.sourceType === 'north' && a.sourceId === app.id)
      if (!hasAlarms) healthyCount++
    }

    for (const group of data.value.groups.filter(g => g.enabled)) {
      if (!group.connected) continue
      const hasAlarms = data.value.alarms.some(a => isAlarmForGroup(a, group.id))
      if (!hasAlarms) healthyCount++
    }

    return Math.round(healthyCount * 100 / total)
  })

  async function refresh() {
    if (loading.value) return
    loading.value = true
    try {
      const res = await operations()
      data.value = res

      const total = res.groups.filter(g => g.enabled).length + res.northApps.filter(n => n.enabled).length

      if (total === 0) {
        history.value.healthy.push(100)
        history.value.warning.push(0)
        history.value.critical.push(0)
      } else {
        let healthyCount = 0
        let warningCount = 0
        let criticalCount = 0

        for (const app of res.northApps.filter(n => n.enabled)) {
          const hasCritical = !app.connected || res.alarms.some(a => a.sourceType === 'north' && a.sourceId === app.id && a.severity === 'critical')
          const hasWarning = app.connected && res.alarms.some(a => a.sourceType === 'north' && a.sourceId === app.id && a.severity === 'warning')

          if (hasCritical) criticalCount++
          else if (hasWarning) warningCount++
          else healthyCount++
        }

        for (const group of res.groups.filter(g => g.enabled)) {
          const hasCritical = !group.connected || res.alarms.some(a => isAlarmForGroup(a, group.id) && a.severity === 'critical')
          const hasWarning = group.connected && res.alarms.some(a => isAlarmForGroup(a, group.id) && a.severity === 'warning')

          if (hasCritical) criticalCount++
          else if (hasWarning) warningCount++
          else healthyCount++
        }

        history.value.healthy.push(Math.round(healthyCount * 100 / total))
        history.value.warning.push(Math.round(warningCount * 100 / total))
        history.value.critical.push(Math.round(criticalCount * 100 / total))
      }

      const now = new Date()
      const timeStr = `${String(now.getHours()).padStart(2, '0')}:${String(now.getMinutes()).padStart(2, '0')}:${String(now.getSeconds()).padStart(2, '0')}`
      history.value.timestamps.push(timeStr)

      for (const values of Object.values(history.value)) {
        if (values.length > 48) values.splice(0, values.length - 48)
      }
      error.value = ''
    } catch (cause: any) {
      error.value = apiErrorMessage(cause, 'Failed to load operations status')
    } finally {
      loading.value = false
    }
  }

  function syncTimer() {
    if (instanceIntervals.size === 0) {
      if (globalTimer) {
        window.clearInterval(globalTimer)
        globalTimer = undefined
      }
      currentInterval = 0
      return
    }
    const nextInterval = Math.min(...instanceIntervals.values())
    if (globalTimer && currentInterval === nextInterval) return
    if (globalTimer) {
      window.clearInterval(globalTimer)
    }
    currentInterval = nextInterval
    globalTimer = window.setInterval(() => {
      if (!document.hidden && !loading.value) {
        void refresh()
      }
    }, currentInterval)
  }

  async function recover(sourceType: string, sourceId: string): Promise<boolean> {
    if (sourceType === 'group' || sourceType === 'tag') {
      await reloadGroup(sourceId)
      await refresh()
      return true
    }
    if (sourceType === 'north') {
      await reloadNorthApp(sourceId)
      await refresh()
      return true
    }
    if (sourceType === 'connection') {
      const affectedGroups = data.value.groups.filter(g => g.enabled && g.connectionId === sourceId)
      for (const g of affectedGroups) {
        await reloadGroup(g.id)
      }
      const probe = await testConnection({ id: sourceId })
      await refresh()
      if (!probe.connected) {
        throw new Error(probe.error || 'Connection probe failed')
      }
      return true
    }
    return false
  }

  onMounted(() => {
    const isFirst = instanceIntervals.size === 0
    instanceIntervals.set(instanceKey, Math.max(1000, refreshInterval))
    if (isFirst) {
      void refresh()
    }
    syncTimer()
  })

  onUnmounted(() => {
    instanceIntervals.delete(instanceKey)
    syncTimer()
  })

  return {
    data,
    loading,
    error,
    connectedConnections,
    enabledConnections,
    connectedGroups,
    enabledGroups,
    connectedNorth,
    enabledNorth,
    criticalAlarms,
    overallHealth,
    history,
    refresh,
    recover
  }
}
