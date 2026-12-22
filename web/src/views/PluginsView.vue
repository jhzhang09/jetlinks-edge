<script setup lang="ts">
import { computed, h, onMounted, ref } from 'vue'
import { NButton, NDataTable, NSpace, useDialog, useMessage, type DataTableColumns } from 'naive-ui'
import {
  listExternalPlugins,
  reloadExternalPlugins,
  uploadExternalPlugin,
  deleteExternalPlugin,
  type ExternalPlugin
} from '@/api'
import { useI18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
const auth = useAuthStore()
const message = useMessage()
const dialog = useDialog()
const plugins = ref<ExternalPlugin[]>([])
const loadErrors = ref<Record<string, string>>({})
const directory = ref('')
const allowUpload = ref(true)
const loading = ref(false)
const uploading = ref(false)
const fileInputRef = ref<HTMLInputElement | null>(null)

const canManageBundles = computed(() => auth.isAdmin && allowUpload.value)
const driverCount = computed(() => plugins.value.filter(item => item.kind === 'driver').length)
const northCount = computed(() => plugins.value.filter(item => item.kind === 'north').length)
const errorEntries = computed(() => Object.entries(loadErrors.value || {}))

async function refresh() {
  loading.value = true
  try {
    const result = await listExternalPlugins()
    plugins.value = result.items || []
    directory.value = result.directory
    loadErrors.value = result.errors || {}
    allowUpload.value = result.allowUpload !== false
  } catch (error: any) {
    message.error(error?.response?.data?.error || error?.message || t('plugins.load_failed'))
  } finally {
    loading.value = false
  }
}

async function reload() {
  loading.value = true
  try {
    const result = await reloadExternalPlugins()
    plugins.value = result.items || []
    loadErrors.value = result.errors || {}
    const changed = result.changes.driverTypes.length + result.changes.northTypes.length
    message.success(t('plugins.reloaded').replace('{count}', String(changed)))
  } catch (error: any) {
    message.error(error?.response?.data?.error || error?.message || t('plugins.reload_failed'))
  } finally {
    loading.value = false
  }
}

function triggerUpload() {
  fileInputRef.value?.click()
}

async function onPickBundle(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  uploading.value = true
  try {
    const result = await uploadExternalPlugin(file)
    plugins.value = result.items || []
    loadErrors.value = result.errors || {}
    message.success(t('plugins.uploaded').replace('{name}', result.installed?.descriptor?.name || file.name))
  } catch (error: any) {
    message.error(error?.response?.data?.error || error?.message || t('plugins.upload_failed'))
  } finally {
    uploading.value = false
  }
}

function onUninstall(plugin: ExternalPlugin) {
  dialog.warning({
    title: t('plugins.uninstall'),
    content: t('plugins.uninstall_confirm').replace('{name}', plugin.descriptor.name).replace('{manifest}', plugin.manifest),
    positiveText: t('tags.confirm'),
    negativeText: t('tags.cancel'),
    onPositiveClick: async () => {
      loading.value = true
      try {
        const result = await deleteExternalPlugin(plugin.manifest)
        plugins.value = result.items || []
        loadErrors.value = result.errors || {}
        message.success(t('plugins.uninstalled').replace('{name}', plugin.descriptor.name))
      } catch (error: any) {
        message.error(error?.response?.data?.error || error?.message || t('common.delete_failed'))
      } finally {
        loading.value = false
      }
    }
  })
}

const columns = computed<DataTableColumns<ExternalPlugin>>(() => [
  {
    title: t('plugins.name'),
    key: 'name',
    render: plugin => h('div', { class: 'plugin-name' }, [
      h('strong', plugin.descriptor.name),
      h('code', plugin.descriptor.type)
    ])
  },
  {
    title: t('plugins.direction'),
    key: 'kind',
    width: 130,
    render: plugin => h('span', { class: `ops-tag ${plugin.kind === 'driver' ? 'cyan' : 'amber'}` }, t(`plugins.kind_${plugin.kind}`))
  },
  {
    title: t('plugins.protocol'),
    key: 'protocolVersion',
    width: 180,
    render: plugin => {
      const pv = plugin.descriptor.protocolVersion || 'jetlinks-edge-plugin/v1'
      const isV2 = pv.includes('v2')
      return h('span', { class: `ops-tag ${isV2 ? 'cyan' : 'dim'}` }, pv)
    }
  },
  {
    title: t('plugins.version'),
    key: 'version',
    width: 110,
    render: plugin => h('code', { class: 'ops-mono' }, plugin.descriptor.version)
  },
  {
    title: t('plugins.capabilities'),
    key: 'capabilities',
    render: plugin => {
      const tags = (plugin.descriptor.capabilities || []).map(value => h('span', { class: 'ops-tag dim' }, value))
      if (plugin.descriptor.bindingSchema && plugin.descriptor.bindingSchema.length > 0) {
        tags.push(h('span', { class: 'ops-tag amber' }, t('plugins.binding_schema')))
      }
      return h('div', { class: 'capabilities' }, tags)
    }
  },
  {
    title: t('plugins.manifest'),
    key: 'manifest',
    width: 210,
    render: plugin => h('code', { class: 'ops-mono' }, plugin.manifest)
  },
  {
    title: t('dash.col_actions'),
    key: 'actions',
    width: 110,
    render: plugin => h(NSpace, { size: 'small' }, () => [
      h(NButton, {
        class: 'ops-mini-button',
        size: 'tiny',
        type: 'error',
        disabled: !canManageBundles.value,
        onClick: () => onUninstall(plugin)
      }, () => t('plugins.uninstall'))
    ])
  }
])

onMounted(refresh)
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <p class="ops-kicker">RUNTIME EXTENSIONS</p>
        <h1 class="ops-title">{{ t('plugins.title') }}</h1>
        <p class="ops-subtitle">{{ t('plugins.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <input
          v-if="canManageBundles"
          ref="fileInputRef"
          type="file"
          accept=".tar.gz,.tgz,.zip"
          style="display: none;"
          @change="onPickBundle"
        />
        <n-button class="ops-mini-button" :loading="loading" @click="refresh">{{ t('plugins.refresh') }}</n-button>
        <n-button v-if="canManageBundles" class="ops-mini-button" :loading="uploading" @click="triggerUpload">{{ t('plugins.upload') }}</n-button>
        <n-button v-if="auth.isAdmin" type="primary" :loading="loading" @click="reload">{{ t('plugins.reload') }}</n-button>
      </div>
    </div>

    <div v-if="!allowUpload" class="ops-panel" style="margin-bottom: 12px; padding: 10px 14px; color: var(--muted);">
      {{ t('plugins.upload_disabled') }}
    </div>

    <section class="plugin-overview">
      <div><span>{{ t('plugins.directory') }}</span><code>{{ directory || '—' }}</code></div>
      <div><span>{{ t('plugins.driver_count') }}</span><strong>{{ driverCount }}</strong></div>
      <div><span>{{ t('plugins.north_count') }}</span><strong>{{ northCount }}</strong></div>
      <div><span>{{ t('plugins.protocol') }}</span><code>jetlinks-edge-plugin/v1, v2</code></div>
    </section>

    <div v-if="errorEntries.length" class="ops-error" style="margin-bottom: 12px;">
      <strong>{{ t('plugins.load_errors') }} ({{ errorEntries.length }}):</strong>
      <div v-for="[file, errMsg] in errorEntries" :key="file" class="ops-mono" style="font-size: 12px; margin-top: 4px;">
        {{ file }} — {{ errMsg }}
      </div>
    </div>

    <div class="ops-table-card">
      <n-data-table :columns="columns" :data="plugins" :loading="loading" :bordered="false" :pagination="false" :scroll-x="1040">
        <template #empty>
          <div class="plugin-empty">
            <strong>{{ t('plugins.empty_title') }}</strong>
            <span>{{ t('plugins.empty_body') }}</span>
          </div>
        </template>
      </n-data-table>
    </div>
  </div>
</template>

<style scoped>
.plugin-overview { display: grid; grid-template-columns: minmax(280px, 2fr) repeat(3, minmax(150px, 1fr)); gap: 1px; margin-bottom: 12px; border: 1px solid var(--line); background: var(--line); }
.plugin-overview > div { min-height: 84px; display: flex; flex-direction: column; justify-content: center; gap: 10px; padding: 14px 16px; background: var(--surface); }
.plugin-overview span { color: var(--muted); font-size: 12px; letter-spacing: .06em; text-transform: uppercase; }
.plugin-overview strong { color: var(--text-strong); font: 650 28px/1 var(--mono); }
.plugin-overview code { color: var(--cyan); font: 12px var(--mono); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
:deep(.plugin-name) { display: flex; flex-direction: column; gap: 3px; }
:deep(.plugin-name strong) { color: var(--text-strong); font-weight: 650; }
:deep(.plugin-name code) { color: var(--muted); font: 11px var(--mono); }
:deep(.capabilities) { display: flex; flex-wrap: wrap; gap: 5px; }
.plugin-empty { min-height: 300px; display: grid; place-content: center; gap: 8px; text-align: center; color: var(--muted); }
.plugin-empty strong { color: var(--text-strong); font-size: 15px; }
@media (max-width: 900px) { .plugin-overview { grid-template-columns: repeat(2, 1fr); } }
@media (max-width: 560px) { .plugin-overview { grid-template-columns: 1fr; } }
</style>
