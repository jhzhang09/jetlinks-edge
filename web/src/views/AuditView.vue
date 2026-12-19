<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { listAudits, type AuditEntry } from '@/api'
import { useI18n } from '@/i18n'

const { t } = useI18n()
const msg = useMessage()
const rows = ref<AuditEntry[]>([])

async function refresh() {
  try {
    const result = await listAudits(100)
    rows.value = result.items || []
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  }
}

onMounted(() => { void refresh() })

function time(value: string) {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString()
}
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <h1 class="ops-title">{{ t('audit.title') }}</h1>
        <p class="ops-subtitle">{{ t('audit.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <button class="ops-button primary" @click="refresh">{{ t('tags.refresh') }}</button>
      </div>
    </div>
    <div class="ops-table-card">
      <table class="ops-table">
        <thead>
          <tr>
            <th>{{ t('audit.col_time') }}</th>
            <th>{{ t('audit.col_user') }}</th>
            <th>{{ t('audit.col_method') }}</th>
            <th>{{ t('audit.col_path') }}</th>
            <th>{{ t('audit.col_status') }}</th>
            <th>{{ t('audit.col_ip') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in rows" :key="row.id">
            <td>{{ time(row.time) }}</td>
            <td>{{ row.username || '—' }}</td>
            <td><code>{{ row.method }}</code></td>
            <td><code>{{ row.path }}</code></td>
            <td>{{ row.status }}</td>
            <td>{{ row.clientIp }}</td>
          </tr>
        </tbody>
      </table>
      <div v-if="!rows.length" class="ops-empty">{{ t('audit.empty') }}</div>
    </div>
  </div>
</template>
