<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { listAudits, type AuditEntry } from '@/api'
import { useI18n } from '@/i18n'

const { t } = useI18n()
const msg = useMessage()
const rows = ref<AuditEntry[]>([])
const filters = reactive({
  username: '',
  method: '',
  path: '',
  status: '',
  limit: 100
})

async function refresh() {
  try {
    const statusText = filters.status.trim()
    let statusNum: number | undefined
    if (statusText) {
      const parsed = Number(statusText)
      if (!Number.isInteger(parsed) || parsed <= 0) {
        msg.warning(t('audit.filter_status'))
        return
      }
      statusNum = parsed
    }
    const result = await listAudits({
      limit: filters.limit,
      username: filters.username,
      method: filters.method,
      path: filters.path,
      status: statusNum
    })
    rows.value = result.items || []
  } catch (err: any) {
    msg.error(err?.response?.data?.error || err?.message || t('common.load_failed'))
  }
}

function resetFilters() {
  filters.username = ''
  filters.method = ''
  filters.path = ''
  filters.status = ''
  filters.limit = 100
  void refresh()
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
    <form class="ops-panel audit-filters" @submit.prevent="refresh">
      <input
        v-model="filters.username"
        class="audit-field"
        type="text"
        :placeholder="t('audit.filter_user')"
      />
      <select v-model="filters.method" class="audit-field" :aria-label="t('audit.filter_method')">
        <option value="">{{ t('audit.all_methods') }}</option>
        <option value="POST">POST</option>
        <option value="PUT">PUT</option>
        <option value="PATCH">PATCH</option>
        <option value="DELETE">DELETE</option>
      </select>
      <input
        v-model="filters.path"
        class="audit-field audit-path"
        type="text"
        :placeholder="t('audit.filter_path')"
      />
      <input
        v-model="filters.status"
        class="audit-field audit-status"
        type="text"
        inputmode="numeric"
        :placeholder="t('audit.filter_status')"
      />
      <select v-model.number="filters.limit" class="audit-field audit-limit" :aria-label="t('audit.filter_limit')">
        <option :value="50">50</option>
        <option :value="100">100</option>
        <option :value="200">200</option>
        <option :value="500">500</option>
      </select>
      <button class="ops-button primary" type="submit">{{ t('audit.search') }}</button>
      <button class="ops-button" type="button" @click="resetFilters">{{ t('audit.reset') }}</button>
    </form>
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
            <td>{{ row.clientIp || '—' }}</td>
          </tr>
        </tbody>
      </table>
      <div v-if="!rows.length" class="ops-empty">{{ t('audit.empty') }}</div>
    </div>
  </div>
</template>

<style scoped>
.audit-filters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 10px 12px;
  margin-bottom: 12px;
}

.audit-field {
  min-height: 36px;
  padding: 0 10px;
  border: 1px solid var(--line-strong);
  border-radius: 2px;
  background: var(--surface-2);
  color: var(--text);
  font-size: 14px;
}

.audit-field:focus-visible {
  outline: 2px solid var(--cyan);
  outline-offset: 1px;
}

.audit-path {
  flex: 1 1 200px;
  min-width: 160px;
}

.audit-status {
  width: 100px;
}

.audit-limit {
  width: 84px;
}
</style>
