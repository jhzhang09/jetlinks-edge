<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NForm, NFormItem, NInput, NModal, NSelect, NSpace, NSpin, useDialog, useMessage } from 'naive-ui'
import { useOperations } from '@/composables/useOperations'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import OpsTrendChart from '@/components/OpsTrendChart.vue'
import { formatGoDateTime } from '@/utils/time'
import {
  exportGatewayConfig,
  importGatewayConfig,
  downloadDiagnosticBundle,
  listStorageBackups,
  createStorageBackup,
  uploadStorageBackup,
  restoreStorageBackup,
  downloadStorageBackup,
  deleteStorageBackup,
  type ConfigImportDryRunResult,
  type GatewayConfigBundle,
  type StorageBackupInfo,
  type StorageBackupStatus
} from '@/api'

const router = useRouter()
const auth = useAuthStore()
const { t, pluginDesc } = useI18n()
const msg = useMessage()
const dialog = useDialog()
const { data, error, connectedConnections, enabledConnections, connectedGroups, enabledGroups, connectedNorth, enabledNorth, criticalAlarms, overallHealth, history, refresh } = useOperations()
const warningAlarms = computed(() => data.value.alarms.filter(item => item.severity === 'warning').length)
const ioCount = computed(() => data.value.groups.reduce((total, group) => total + Object.entries(group.stats || {}).reduce((sum, [key, value]) => key.startsWith('ok.') ? sum + value : sum, 0), 0))
const ioErrors = computed(() => data.value.groups.reduce((total, group) => total + (group.stats?.err || 0), 0))
const diskQueuePending = computed(() => (data.value.northApps || []).reduce((sum, app) => sum + (app.stats?.queueDepth ?? app.stats?.diskQueueDepth ?? 0) + (app.stats?.deliveryQueued || 0), 0))
const eventBusDropped = computed(() => data.value.runtime?.eventBusDropped || 0)
const health = overallHealth
const time = formatGoDateTime

const exporting = ref(false)
const exportingDiag = ref(false)
const showImport = ref(false)
const importing = ref(false)
const previewing = ref(false)
const importMode = ref<'merge' | 'replace'>('merge')
const importText = ref('')
const importDiff = ref<ConfigImportDryRunResult | null>(null)
const DIFF_ORDER = ['connections', 'northApps', 'groups', 'bindings', 'tags', 'templates', 'rules']

async function onExportConfig() {
  exporting.value = true
  try {
    const bundle = await exportGatewayConfig()
    const blob = new Blob([JSON.stringify(bundle, null, 2)], { type: 'application/json;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `jetlinks-edge-config-${new Date().toISOString().slice(0, 10)}.json`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
    msg.success(t('dash.export_success'))
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  } finally {
    exporting.value = false
  }
}

async function onExportDiagnostics() {
  exportingDiag.value = true
  try {
    await downloadDiagnosticBundle()
    msg.success(t('dash.diagnostics_success'))
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  } finally {
    exportingDiag.value = false
  }
}

const showBackups = ref(false)
const backupsLoading = ref(false)
const backupCreating = ref(false)
const backupUploading = ref(false)
const backupRestoring = ref(false)
const backupSupported = ref(true)
const backupDriver = ref('sqlite')
const backupStatus = ref<StorageBackupStatus | null>(null)
const backups = ref<StorageBackupInfo[]>([])
const backupFileRef = ref<HTMLInputElement | null>(null)

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

const backupPolicyText = computed(() => {
  const st = backupStatus.value
  const maxKeep = st?.maxKeep || 10
  if (st && st.backupIntervalSec > 0) {
    return t('backup.policy_auto').replace('{interval}', String(st.backupIntervalSec)).replace('{max}', String(maxKeep))
  }
  return t('backup.policy_manual').replace('{max}', String(maxKeep))
})

async function loadBackups() {
  backupsLoading.value = true
  try {
    const res = await listStorageBackups()
    backupSupported.value = res.supported
    backupDriver.value = res.driver || 'sqlite'
    backupStatus.value = res.status || null
    backups.value = res.items || []
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  } finally {
    backupsLoading.value = false
  }
}

function openBackupsModal() {
  showBackups.value = true
  void loadBackups()
}

function triggerUploadBackup() {
  backupFileRef.value?.click()
}

async function onPickBackupFile(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  backupUploading.value = true
  try {
    const info = await uploadStorageBackup(file)
    msg.success(t('backup.uploaded').replace('{name}', info.name))
    await loadBackups()
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.save_failed'))
  } finally {
    backupUploading.value = false
  }
}

async function onCreateBackup() {
  backupCreating.value = true
  try {
    const info = await createStorageBackup()
    msg.success(t('backup.created').replace('{name}', info.name))
    await loadBackups()
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.save_failed'))
  } finally {
    backupCreating.value = false
  }
}

function onRestoreBackup(name: string) {
  dialog.warning({
    title: t('backup.restore'),
    content: t('backup.restore_confirm').replace('{name}', name),
    positiveText: t('tags.confirm'),
    negativeText: t('conn.cancel'),
    onPositiveClick: async () => {
      backupRestoring.value = true
      try {
        const res = await restoreStorageBackup(name)
        msg.success(
          t('backup.restored')
            .replace('{name}', res.restoredFrom)
            .replace('{tables}', String(res.tablesRestored))
            .replace('{pre}', res.preRestoreBackup)
        )
        await Promise.all([loadBackups(), refresh()])
      } catch (err: any) {
        msg.error(err?.response?.data?.error || err?.message || t('common.save_failed'))
      } finally {
        backupRestoring.value = false
      }
    }
  })
}

async function onDownloadBackup(name: string) {
  try {
    await downloadStorageBackup(name)
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  }
}

function onDeleteBackup(name: string) {
  dialog.warning({
    title: t('gw.action_del'),
    content: t('backup.delete_confirm').replace('{name}', name),
    positiveText: t('tags.confirm'),
    negativeText: t('conn.cancel'),
    onPositiveClick: async () => {
      try {
        await deleteStorageBackup(name)
        msg.success(t('backup.deleted'))
        await loadBackups()
      } catch (err: any) {
        msg.error(err?.response?.data?.error || err?.message || t('common.delete_failed'))
      }
    }
  })
}

function openImportModal() {
  importMode.value = 'merge'
  importText.value = ''
  importDiff.value = null
  showImport.value = true
}

function onSelectImportFile(ev: Event) {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  const reader = new FileReader()
  reader.onload = () => {
    importText.value = String(reader.result || '')
    importDiff.value = null
  }
  reader.readAsText(file)
}

async function onPreviewImport() {
  let bundle: GatewayConfigBundle
  try {
    bundle = JSON.parse(importText.value)
  } catch (err: any) {
    msg.error(err?.message || 'Invalid JSON')
    return
  }
  previewing.value = true
  try {
    importDiff.value = await importGatewayConfig(bundle, importMode.value, { dryRun: true }) as ConfigImportDryRunResult
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  } finally {
    previewing.value = false
  }
}

async function onImportConfirm() {
  let bundle: GatewayConfigBundle
  try {
    bundle = JSON.parse(importText.value)
  } catch (err: any) {
    msg.error(err?.message || 'Invalid JSON')
    return false
  }
  importing.value = true
  try {
    await importGatewayConfig(bundle, importMode.value)
    msg.success(t('dash.import_success'))
    showImport.value = false
    importDiff.value = null
    await refresh()
    return true
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.save_failed'))
    return false
  } finally {
    importing.value = false
  }
}

const protoFilter = ref('')
const stateFilter = ref('')
const protoOptions = computed(() => Array.from(new Set(data.value.groups.map(g => g.driver).filter(Boolean))).sort())
const filteredGroups = computed(() => data.value.groups.filter(g => {
  if (protoFilter.value && g.driver !== protoFilter.value) return false
  if (stateFilter.value === 'online' && !g.connected) return false
  if (stateFilter.value === 'offline' && (!g.enabled || g.connected)) return false
  if (stateFilter.value === 'disabled' && g.enabled) return false
  return true
}))

function getPluginStyle(type: string) {
  const t = type.toLowerCase()
  if (t.includes('modbus')) {
    return { bg: 'linear-gradient(135deg, #4ad7a2 0%, #208e67 100%)', color: '#070b10' }
  } else if (t.includes('mqtt')) {
    return { bg: 'linear-gradient(135deg, #31c5e7 0%, #177a90 100%)', color: '#070b10' }
  } else if (t.includes('opc')) {
    return { bg: 'linear-gradient(135deg, #f0b54d 0%, #a4721c 100%)', color: '#070b10' }
  } else if (t.includes('http') || t.includes('webhook')) {
    return { bg: 'linear-gradient(135deg, #f06473 0%, #ab3744 100%)', color: '#070b10' }
  } else if (t.includes('tcp') || t.includes('udp')) {
    return { bg: 'linear-gradient(135deg, #a78bfa 0%, #6d28d9 100%)', color: '#070b10' }
  }
  return { bg: 'linear-gradient(135deg, #738896 0%, #3a4b56 100%)', color: '#070b10' }
}
</script>

<template>
  <div class="ops-page dashboard">
    <div class="ops-heading">
      <div><h1 class="ops-title">{{ t('dash.overview') }}</h1><p class="ops-subtitle">{{ t('dash.subtitle_main') }}</p></div>
      <div class="ops-actions">
        <button class="ops-button" @click="refresh">{{ t('devices.refresh') }}</button>
        <button class="ops-button" @click="router.push('/monitor')">{{ t('nav.monitor') }}</button>
        <button class="ops-button" @click="router.push('/templates')">{{ t('nav.templates') }}</button>
        <button v-if="auth.isAdmin" class="ops-button" :disabled="exporting" @click="onExportConfig">{{ t('dash.export_config') }}</button>
        <button v-if="auth.isAdmin" class="ops-button" @click="openImportModal">{{ t('dash.import_config') }}</button>
        <button v-if="auth.isAdmin" class="ops-button" :disabled="exportingDiag" @click="onExportDiagnostics">{{ t('dash.export_diagnostics') }}</button>
        <button v-if="auth.isAdmin" class="ops-button" @click="openBackupsModal">{{ t('dash.backups') }}</button>
        <button class="ops-button primary" @click="router.push('/topology')">{{ t('dash.quick_ops') }}</button>
      </div>
    </div>
    <div v-if="error" class="ops-error">{{ error }}</div>

    <section class="ops-panel health-panel">
      <header class="ops-panel-header">
        <h2 class="ops-panel-title">{{ t('dash.health_overview') }}</h2>
        <span v-if="data.runtime.version" class="ops-panel-meta">{{ t('dash.sys_version') }}: {{ data.runtime.version }}</span>
      </header>
      <div class="health-strip">
        <div><span>{{ t('col.channels') }}</span><strong>{{ data.connections?.length || 0 }}</strong><small><b>{{ connectedConnections }}</b> {{ t('common.online') }}&nbsp;&nbsp;{{ (data.connections?.length || 0) - connectedConnections }} {{ t('common.offline') }}</small></div>
        <div><span>{{ t('dash.groups') }}</span><strong>{{ data.groups.length }}</strong><small><b>{{ connectedGroups }}</b> {{ t('common.online') }}&nbsp;&nbsp;{{ data.groups.length - connectedGroups }} {{ t('common.offline') }}</small></div>
        <div><span>{{ t('north.total_count') }}</span><strong>{{ data.northApps.length }}</strong><small><b>{{ connectedNorth }}</b> {{ t('common.online') }}&nbsp;&nbsp;{{ data.northApps.length - connectedNorth }} {{ t('common.offline') }}</small></div>
        <div class="health-score"><span>{{ t('dash.health_score') }}</span><strong>{{ health }}%</strong><small>{{ t('severity.critical') }} {{ criticalAlarms }} · {{ t('severity.warning') }} {{ warningAlarms }}</small></div>
        <div><span>{{ t('dash.data_collect') }}</span><strong>{{ ioCount }}</strong><small><b>{{ t('dash.success') }}</b>&nbsp;&nbsp;{{ t('dash.failed') }} {{ ioErrors }}</small></div>
        <div><span>{{ t('dash.gw_status') }}</span><strong class="cyan">{{ t('dash.status_normal') }}</strong><small>{{ t('dash.tasks_count').replace('{count}', String(enabledGroups)) }}</small><small>{{ t('dash.disk_queue') }}: <b>{{ diskQueuePending }}</b> · {{ t('dash.eventbus_dropped') }}: {{ eventBusDropped }}</small></div>
      </div>
    </section>

    <div class="overview-middle">
      <section class="ops-panel trend-panel">
        <header class="ops-panel-header"><h2 class="ops-panel-title">{{ t('dash.health_trend') }}</h2><span class="ops-panel-meta">{{ t('dash.realtime_snapshot') }}</span></header>
        <div class="legend"><span class="good">{{ t('dash.legend_health') }}</span><span class="warn">{{ t('dash.legend_warn') }}</span><span class="bad">{{ t('dash.legend_bad') }}</span></div>
        <div class="chart"><OpsTrendChart :healthy="history.healthy" :warning="history.warning" :critical="history.critical" :timestamps="history.timestamps" /></div>
      </section>
      <section class="ops-panel active-alarms">
        <header class="ops-panel-header"><h2 class="ops-panel-title">{{ t('dash.active_alarms_count') }} <b>{{ data.alarms.length }}</b></h2><button @click="router.push('/alarms')">{{ t('log.view_all') }}</button></header>
        <div class="alarm-rows"><button v-for="alarm in data.alarms.slice(0, 7)" :key="alarm.id" @click="router.push(alarm.route)"><b :class="alarm.severity">{{ t('severity.' + alarm.severity) }}</b><span>{{ alarm.message || t('alarms.evidence_desc').replace('{msg}', '') }}</span><small>{{ alarm.sourceName }}</small><time>{{ time(alarm.time) }}</time></button><div v-if="!data.alarms.length" class="ops-empty">{{ t('dash.no_active_alarms') }}</div></div>
      </section>
    </div>

    <section class="ops-panel plugins-panel">
      <header class="ops-panel-header">
        <h2 class="ops-panel-title">{{ t('dash.plugin_ecosystem') }}</h2>
        <span class="ops-panel-meta">{{ t('dash.loaded_plugins').replace('{south}', String(data.driverPlugins.length)).replace('{north}', String(data.northPlugins.length)) }}</span>
      </header>
      <div class="ops-panel-body plugins-body">
        <div class="plugin-section">
		  <h3 class="plugin-section-title">{{ t('dash.south_drivers') }} <small>Southbound Plugins</small></h3>
          <div class="plugin-grid">
            <div v-for="plugin in data.driverPlugins" :key="plugin.type" class="plugin-card">
              <div class="plugin-card-icon">
                <div class="icon-avatar" :style="{ background: getPluginStyle(plugin.type).bg, color: getPluginStyle(plugin.type).color }">
                  {{ (plugin.name || '?').charAt(0).toUpperCase() }}
                </div>
              </div>
              <div class="plugin-card-content">
                <div class="plugin-title-row">
                  <span class="plugin-name" :title="plugin.name">{{ plugin.name }}</span>
                  <span class="plugin-version">v{{ plugin.version }}</span>
                </div>
                <p class="plugin-desc" :title="pluginDesc(plugin) || t('dash.no_desc')">{{ pluginDesc(plugin) || t('dash.no_desc') }}</p>
			  <div class="plugin-tags">
				<span class="plugin-type-tag">{{ plugin.type }}</span>
				<span class="plugin-cap-tag">{{ t(plugin.runtime === 'external-process' ? 'plugins.runtime_external' : 'plugins.runtime_builtin') }}</span>
				<span v-for="cap in plugin.capabilities || []" :key="cap" class="plugin-cap-tag">{{ cap }}</span>
                </div>
              </div>
            </div>
            <div v-if="!data.driverPlugins.length" class="ops-empty min-h-60">{{ t('dash.empty_south') }}</div>
          </div>
        </div>

        <div class="plugin-section">
		  <h3 class="plugin-section-title">{{ t('dash.north_channels') }} <small>Northbound Plugins</small></h3>
          <div class="plugin-grid">
            <div v-for="plugin in data.northPlugins" :key="plugin.type" class="plugin-card">
              <div class="plugin-card-icon">
                <div class="icon-avatar" :style="{ background: getPluginStyle(plugin.type).bg, color: getPluginStyle(plugin.type).color }">
                  {{ (plugin.name || '?').charAt(0).toUpperCase() }}
                </div>
              </div>
              <div class="plugin-card-content">
                <div class="plugin-title-row">
                  <span class="plugin-name" :title="plugin.name">{{ plugin.name }}</span>
                  <span class="plugin-version">v{{ plugin.version }}</span>
                </div>
                <p class="plugin-desc" :title="pluginDesc(plugin) || t('dash.no_desc')">{{ pluginDesc(plugin) || t('dash.no_desc') }}</p>
			  <div class="plugin-tags">
				<span class="plugin-type-tag">{{ plugin.type }}</span>
				<span class="plugin-cap-tag">{{ t(plugin.runtime === 'external-process' ? 'plugins.runtime_external' : 'plugins.runtime_builtin') }}</span>
				<span v-for="cap in plugin.capabilities || []" :key="cap" class="plugin-cap-tag">{{ cap }}</span>
                </div>
              </div>
            </div>
            <div v-if="!data.northPlugins.length" class="ops-empty min-h-60">{{ t('dash.empty_north') }}</div>
          </div>
        </div>
      </div>
    </section>

    <section class="ops-panel devices">
      <header class="ops-panel-header">
        <h2 class="ops-panel-title">{{ t('dash.groups_overview') }}</h2>
        <div class="table-tools">
          <select v-model="protoFilter" class="ops-native-field" :aria-label="t('dash.all_proto')">
            <option value="">{{ t('dash.all_proto') }}</option>
            <option v-for="proto in protoOptions" :key="proto" :value="proto">{{ proto }}</option>
          </select>
          <select v-model="stateFilter" class="ops-native-field" :aria-label="t('dash.all_state')">
            <option value="">{{ t('dash.all_state') }}</option>
            <option value="online">{{ t('common.online') }}</option>
            <option value="offline">{{ t('common.offline') }}</option>
            <option value="disabled">{{ t('common.disable') }}</option>
          </select>
          <strong>{{ t('common.items_total').replace('{count}', String(filteredGroups.length)) }}</strong>
        </div>
      </header>
      <table class="ops-table"><thead><tr><th>{{ t('dash.col_status') }}</th><th>{{ t('dash.col_group_name') }}</th><th>{{ t('dash.col_ids') }}</th><th>{{ t('dash.col_proto') }}</th><th>{{ t('dash.col_interval') }}</th><th>{{ t('dash.col_last_time') }}</th><th>{{ t('dash.col_data') }}</th><th>{{ t('dash.col_actions') }}</th></tr></thead><tbody>
        <tr v-for="group in filteredGroups" :key="group.id" @click="router.push(`/groups/${group.id}`)"><td><b class="state" :class="group.connected ? 'live' : group.enabled ? 'dead' : 'warn'">{{ group.connected ? t('common.online') : group.enabled ? t('common.offline') : t('common.disable') }}</b></td><td class="main-cell">{{ group.name }}</td><td class="ops-mono">{{ group.deviceId || group.id }}</td><td>{{ group.driver }}</td><td>{{ group.intervalMs }} ms</td><td>{{ time(group.lastTime) }}</td><td class="cyan">{{ t('dash.tags_count').replace('{count}', String(group.valueCount)) }}</td><td>{{ t('common.detail') }} ···</td></tr>
      </tbody></table><div v-if="!filteredGroups.length" class="ops-empty">{{ t('dash.empty_groups') }}</div>
    </section>

    <n-modal
      v-model:show="showImport"
      class="ops-dialog ops-dialog-wide"
      preset="dialog"
      :title="t('dash.import_config')"
      :positive-text="t('tags.confirm')"
      :negative-text="t('conn.cancel')"
      :loading="importing"
      @positive-click="onImportConfirm"
    >
      <n-form label-placement="top" size="small">
        <n-form-item :label="t('dash.import_mode')">
          <n-select
            v-model:value="importMode"
            :options="[
              { label: t('dash.import_merge'), value: 'merge' },
              { label: t('dash.import_replace'), value: 'replace' }
            ]"
            @update:value="importDiff = null"
          />
        </n-form-item>
        <div v-if="importMode === 'replace'" class="ops-info" style="margin-bottom: 10px;">
          <p>{{ t('dash.import_replace_warn') }}</p>
        </div>
        <n-form-item :label="t('dash.import_select_file')">
          <input type="file" accept=".json,application/json" @change="onSelectImportFile" />
        </n-form-item>
        <n-form-item :label="t('dash.import_json')">
          <n-input
            v-model:value="importText"
            type="textarea"
            :rows="8"
            placeholder='{"version":"1.0","connections":[],"northApps":[],"groups":[]}'
            @update:value="importDiff = null"
          />
        </n-form-item>
      </n-form>

      <div style="margin-bottom: 12px;">
        <n-button size="small" :loading="previewing" :disabled="!importText.trim()" @click="onPreviewImport">
          {{ t('dash.import_dry_run') }}
        </n-button>
      </div>

      <div v-if="importDiff" class="ops-panel" style="padding: 10px;">
        <div style="font-size: 12px; font-weight: 600; margin-bottom: 8px; color: var(--text-strong);">
          {{ t('dash.import_diff_title') }} ({{ importDiff.mode }})
        </div>
        <table class="ops-table">
          <thead>
            <tr>
              <th>{{ t('dash.diff_resource') }}</th>
              <th>{{ t('dash.diff_add') }}</th>
              <th>{{ t('dash.diff_update') }}</th>
              <th>{{ t('dash.diff_remove') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="key in DIFF_ORDER" :key="key">
              <td>{{ t('dash.diff_' + key) }}</td>
              <td :class="importDiff.diff[key]?.add?.length ? 'cyan' : ''">{{ importDiff.diff[key]?.add?.length || 0 }}</td>
              <td>{{ importDiff.diff[key]?.update?.length || 0 }}</td>
              <td :style="importDiff.diff[key]?.remove?.length ? 'color: var(--red); font-weight: 600;' : ''">{{ importDiff.diff[key]?.remove?.length || 0 }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </n-modal>

    <n-modal
      v-model:show="showBackups"
      class="ops-dialog ops-dialog-wide"
      preset="dialog"
      :title="t('backup.title')"
    >
      <p style="margin: 0 0 6px; font-size: 12.5px; color: var(--muted);">{{ t('backup.hint') }}</p>
      <p style="margin: 0 0 10px; font-size: 12px; color: var(--dim);">
        {{ backupPolicyText }}
        <span v-if="backupStatus?.lastBackupAt" style="margin-left: 10px;">
          {{ t('backup.last_time').replace('{time}', time(backupStatus.lastBackupAt)) }}
        </span>
      </p>
      <div v-if="!backupSupported" class="ops-info" style="margin-bottom: 10px;">
        <p>{{ t('backup.unsupported').replace('{driver}', backupDriver) }}</p>
      </div>
      <input
        ref="backupFileRef"
        type="file"
        accept=".db,.sqlite,.sqlite3"
        style="display: none;"
        @change="onPickBackupFile"
      />
      <div style="display: flex; justify-content: flex-end; gap: 8px; margin-bottom: 12px;">
        <n-button size="small" :loading="backupsLoading" @click="loadBackups">{{ t('backup.refresh') }}</n-button>
        <n-button size="small" :disabled="!backupSupported" :loading="backupUploading" @click="triggerUploadBackup">
          {{ t('backup.upload') }}
        </n-button>
        <n-button size="small" type="primary" :disabled="!backupSupported" :loading="backupCreating" @click="onCreateBackup">
          {{ t('backup.create') }}
        </n-button>
      </div>
      <n-spin :show="backupsLoading || backupRestoring">
        <div v-if="backups.length" class="ops-table-card">
          <table class="ops-table">
            <thead>
              <tr>
                <th>{{ t('backup.col_name') }}</th>
                <th>{{ t('backup.col_size') }}</th>
                <th>{{ t('backup.col_time') }}</th>
                <th>{{ t('backup.col_actions') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="b in backups" :key="b.name">
                <td class="ops-mono">{{ b.name }}</td>
                <td class="ops-mono">{{ formatBytes(b.sizeBytes) }}</td>
                <td class="ops-mono">{{ time(b.createdAt) }}</td>
                <td>
                  <n-space size="small" :wrap="false">
                    <n-button size="tiny" type="info" @click="onDownloadBackup(b.name)">{{ t('backup.download') }}</n-button>
                    <n-button size="tiny" type="warning" :disabled="!backupSupported || backupRestoring" @click="onRestoreBackup(b.name)">{{ t('backup.restore') }}</n-button>
                    <n-button size="tiny" type="error" @click="onDeleteBackup(b.name)">{{ t('gw.action_del') }}</n-button>
                  </n-space>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-else class="ops-empty">{{ t('backup.empty') }}</div>
      </n-spin>
    </n-modal>
  </div>
</template>

<style scoped>
.health-panel { margin-bottom: 12px; }.health-strip { display: grid; grid-template-columns: repeat(6, 1fr); }.health-strip > div { min-height: 118px; padding: 16px 18px; border-right: 1px solid var(--line); }.health-strip > div:last-child { border: 0; }.health-strip span, .health-strip small { display: block; color: var(--muted); font-size: 12px; }.health-strip strong { display: block; margin: 13px 0 10px; color: var(--text-strong); font: 650 28px/1 var(--mono); }.health-strip small b, .cyan { color: var(--cyan); }.health-score strong { color: var(--green); }
.overview-middle { display: grid; grid-template-columns: 1.1fr .9fr; gap: 12px; margin-bottom: 12px; }.trend-panel, .active-alarms { min-height: 310px; }.legend { height: 36px; display: flex; align-items: center; gap: 20px; padding: 0 15px; color: var(--muted); font-size: 12px; }.legend span::before { content: ""; display: inline-block; width: 14px; height: 2px; margin-right: 6px; vertical-align: middle; background: currentColor; }.legend .good { color: var(--cyan); }.legend .warn { color: var(--amber); }.legend .bad { color: var(--red); }.chart { height: 225px; padding: 0 10px 10px; }
.active-alarms header button { border: 0; background: transparent; color: var(--cyan); font-size: 12px; cursor: pointer; }.active-alarms header b { color: white; background: var(--red); padding: 2px 6px; }.alarm-rows button { width: 100%; min-height: 42px; display: grid; grid-template-columns: 52px 1fr 110px 150px; align-items: center; gap: 8px; padding: 0 12px; border: 0; border-bottom: 1px solid var(--line); background: transparent; color: var(--muted); font-size: 12px; text-align: left; cursor: pointer; }.alarm-rows button:hover { background: #10202a; }.alarm-rows b { color: var(--amber); }.alarm-rows b.critical { color: var(--red); }.alarm-rows span { color: var(--text); }.alarm-rows time { font: 12px var(--mono); }

/* 网关插件生态样式 */
.plugins-panel { margin-bottom: 12px; }
.plugins-body { display: grid; grid-template-columns: 1fr 1fr; gap: 24px; padding: 16px; }
.plugin-section { min-width: 0; }
.plugin-section-title { margin: 0 0 14px 0; color: var(--text-strong); font-size: 14px; font-weight: 650; text-transform: uppercase; border-bottom: 1px dashed var(--line); padding-bottom: 6px; }
.plugin-section-title small { font-size: 12px; color: var(--dim); margin-left: 6px; text-transform: none; }
.plugin-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 10px; }
.plugin-card { display: flex; gap: 12px; padding: 12px; background: var(--surface-2); border: 1px solid var(--line); border-radius: 4px; transition: all 0.25s ease; min-width: 0; }
.plugin-card:hover { border-color: rgba(49, 197, 231, 0.45); background: var(--surface-3); box-shadow: 0 4px 16px rgba(49, 197, 231, 0.08); transform: translateY(-1px); }
.plugin-card-icon { flex-shrink: 0; }
.icon-avatar { width: 38px; height: 38px; border-radius: 50%; display: grid; place-items: center; font-weight: 700; font-size: 16px; font-family: var(--mono); transition: transform 0.25s ease; }
.plugin-card:hover .icon-avatar { transform: scale(1.05); }
.plugin-card-content { flex-grow: 1; min-width: 0; }
.plugin-title-row { display: flex; justify-content: space-between; align-items: center; gap: 8px; margin-bottom: 5px; }
.plugin-name { color: var(--text-strong); font-size: 14px; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.plugin-version { font-size: 11px; font-family: var(--mono); color: var(--muted); border: 1px solid var(--line); padding: 0px 4px; border-radius: 2px; background: rgba(255,255,255,0.01); }
.plugin-desc { color: var(--muted); font-size: 13px; line-height: 1.4; margin: 0 0 10px 0; height: 38px; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; text-overflow: ellipsis; }
.plugin-tags { display: flex; flex-wrap: wrap; gap: 5px; }
.plugin-type-tag { font-family: var(--mono); font-size: 11px; color: var(--muted); background: var(--surface-3); padding: 1px 4px; border-radius: 2px; border: 1px solid var(--line); }
.plugin-cap-tag { font-size: 11px; color: var(--cyan); background: rgba(49, 197, 231, 0.08); border: 1px solid rgba(49, 197, 231, 0.2); padding: 1px 4px; border-radius: 2px; text-transform: uppercase; }
.min-h-60 { min-height: 60px; }

.table-tools { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }.table-tools strong { color: var(--muted); font-size: 12px; white-space: nowrap; }.state { font-size: 12px; }.state.live { color: var(--green); }.state.dead { color: var(--red); }.state.warn { color: var(--amber); }
@media (max-width: 1250px) { .health-strip { grid-template-columns: repeat(3, 1fr); }.overview-middle { grid-template-columns: 1fr; }.plugins-body { grid-template-columns: 1fr; } } @media (max-width: 720px) { .health-strip { grid-template-columns: repeat(2, 1fr); }.devices { overflow-x: auto; }.ops-table { min-width: 900px; } }
</style>
