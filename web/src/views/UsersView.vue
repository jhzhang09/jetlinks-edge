<script setup lang="ts">
import { computed, h, onMounted, reactive, ref } from 'vue'
import {
  NButton,
  NDataTable,
  NForm,
  NFormItem,
  NInput,
  NModal,
  NSelect,
  NSpace,
  useDialog,
  useMessage,
  type DataTableColumns
} from 'naive-ui'
import {
  createUser,
  deleteUser,
  listUsers,
  updateUser,
  type UserRecord,
  type UserRole
} from '@/api'
import { useAuthStore } from '@/stores/auth'
import { useI18n } from '@/i18n'
import { apiErrorMessage } from '@/utils/error'
import { formatGoDateTime } from '@/utils/time'

const { t } = useI18n()
const auth = useAuthStore()
const message = useMessage()
const dialog = useDialog()

const users = ref<UserRecord[]>([])
const loading = ref(false)
const submitting = ref(false)

const adminCount = computed(() => users.value.filter(u => u.role === 'admin').length)
const viewerCount = computed(() => users.value.filter(u => u.role === 'viewer').length)

const roleOptions = computed(() => [
  { label: t('users.role_viewer'), value: 'viewer' },
  { label: t('users.role_admin'), value: 'admin' }
])

const showCreate = ref(false)
const createForm = reactive<{ username: string; password: string; role: UserRole }>({
  username: '',
  password: '',
  role: 'viewer'
})

const showEdit = ref(false)
const editingUser = ref<UserRecord | null>(null)
const editForm = reactive<{ role: UserRole; password: string }>({
  role: 'viewer',
  password: ''
})

async function refresh() {
  loading.value = true
  try {
    const res = await listUsers()
    users.value = res.items || []
  } catch (err) {
    message.error(apiErrorMessage(err, t('common.load_failed')))
  } finally {
    loading.value = false
  }
}

function openCreate() {
  createForm.username = ''
  createForm.password = ''
  createForm.role = 'viewer'
  showCreate.value = true
}

async function submitCreate() {
  if (!createForm.username.trim() || !createForm.password) {
    message.warning(t('users.form_required'))
    return
  }
  submitting.value = true
  try {
    await createUser({
      username: createForm.username.trim(),
      password: createForm.password,
      role: createForm.role
    })
    message.success(t('users.created'))
    showCreate.value = false
    await refresh()
  } catch (err) {
    message.error(apiErrorMessage(err, t('common.save_failed')))
  } finally {
    submitting.value = false
  }
}

function openEdit(row: UserRecord) {
  editingUser.value = row
  editForm.role = row.role
  editForm.password = ''
  showEdit.value = true
}

async function submitEdit() {
  if (!editingUser.value) return
  const payload: { role?: UserRole; password?: string } = {}
  if (editForm.role !== editingUser.value.role) payload.role = editForm.role
  if (editForm.password) payload.password = editForm.password
  if (!payload.role && !payload.password) {
    showEdit.value = false
    return
  }
  submitting.value = true
  try {
    await updateUser(editingUser.value.id, payload)
    message.success(t('users.updated'))
    showEdit.value = false
    await refresh()
  } catch (err) {
    message.error(apiErrorMessage(err, t('common.save_failed')))
  } finally {
    submitting.value = false
  }
}

function confirmDelete(row: UserRecord) {
  dialog.warning({
    title: t('users.delete_title'),
    content: t('users.delete_confirm').replace('{name}', row.username),
    positiveText: t('tags.confirm'),
    negativeText: t('tags.cancel'),
    onPositiveClick: async () => {
      try {
        await deleteUser(row.id)
        message.success(t('users.deleted'))
        await refresh()
      } catch (err) {
        message.error(apiErrorMessage(err, t('common.delete_failed')))
      }
    }
  })
}

const columns = computed<DataTableColumns<UserRecord>>(() => [
  {
    title: t('users.col_username'),
    key: 'username',
    render: row => h('div', { class: 'user-cell' }, [
      h('strong', row.username),
      row.id === auth.user?.id ? h('span', { class: 'ops-tag cyan' }, t('users.self_badge')) : null
    ])
  },
  {
    title: t('users.col_role'),
    key: 'role',
    width: 140,
    render: row => h(
      'span',
      { class: `ops-tag ${row.role === 'admin' ? 'amber' : 'dim'}` },
      row.role === 'admin' ? t('users.role_admin') : t('users.role_viewer')
    )
  },
  {
    title: t('users.col_created'),
    key: 'createdAt',
    width: 200,
    render: row => h('span', { class: 'ops-mono' }, formatGoDateTime(row.createdAt))
  },
  {
    title: t('users.col_updated'),
    key: 'updatedAt',
    width: 200,
    render: row => h('span', { class: 'ops-mono' }, formatGoDateTime(row.updatedAt))
  },
  {
    title: t('dash.col_actions'),
    key: 'actions',
    width: 170,
    render: row => h(NSpace, { size: 'small' }, () => [
      h(NButton, { class: 'ops-mini-button', size: 'tiny', onClick: () => openEdit(row) }, () => t('users.edit')),
      h(
        NButton,
        {
          class: 'ops-mini-button',
          size: 'tiny',
          type: 'error',
          disabled: row.id === auth.user?.id,
          onClick: () => confirmDelete(row)
        },
        () => t('users.delete')
      )
    ])
  }
])

onMounted(refresh)
</script>

<template>
  <div class="ops-page">
    <div class="ops-heading">
      <div>
        <p class="ops-kicker">ACCESS CONTROL</p>
        <h1 class="ops-title">{{ t('users.title') }}</h1>
        <p class="ops-subtitle">{{ t('users.subtitle') }}</p>
      </div>
      <div class="ops-actions">
        <n-button class="ops-mini-button" :loading="loading" @click="refresh">{{ t('tags.refresh') }}</n-button>
        <n-button type="primary" @click="openCreate">{{ t('users.create') }}</n-button>
      </div>
    </div>

    <section class="users-overview">
      <div><span>{{ t('users.total') }}</span><strong>{{ users.length }}</strong></div>
      <div><span>{{ t('users.role_admin') }}</span><strong>{{ adminCount }}</strong></div>
      <div><span>{{ t('users.role_viewer') }}</span><strong>{{ viewerCount }}</strong></div>
    </section>

    <div class="ops-table-card">
      <n-data-table :columns="columns" :data="users" :loading="loading" :bordered="false" :pagination="false" :scroll-x="820" />
    </div>

    <n-modal v-model:show="showCreate" preset="card" :title="t('users.create')" style="width: 440px;">
      <n-form label-placement="top" @submit.prevent="submitCreate">
        <n-form-item :label="t('users.col_username')">
          <n-input v-model:value="createForm.username" :placeholder="t('users.username_placeholder')" />
        </n-form-item>
        <n-form-item :label="t('users.password')">
          <n-input v-model:value="createForm.password" type="password" show-password-on="click" :placeholder="t('users.password_placeholder')" />
        </n-form-item>
        <n-form-item :label="t('users.col_role')">
          <n-select v-model:value="createForm.role" :options="roleOptions" />
        </n-form-item>
        <n-space justify="end">
          <n-button @click="showCreate = false">{{ t('tags.cancel') }}</n-button>
          <n-button type="primary" :loading="submitting" @click="submitCreate">{{ t('tags.confirm') }}</n-button>
        </n-space>
      </n-form>
    </n-modal>

    <n-modal v-model:show="showEdit" preset="card" :title="t('users.edit_title')" style="width: 440px;">
      <n-form v-if="editingUser" label-placement="top" @submit.prevent="submitEdit">
        <n-form-item :label="t('users.col_username')">
          <n-input :value="editingUser.username" disabled />
        </n-form-item>
        <n-form-item :label="t('users.col_role')">
          <n-select
            v-model:value="editForm.role"
            :options="roleOptions"
            :disabled="editingUser.id === auth.user?.id"
          />
        </n-form-item>
        <n-form-item :label="t('users.reset_password')">
          <n-input
            v-model:value="editForm.password"
            type="password"
            show-password-on="click"
            :placeholder="t('users.reset_password_placeholder')"
          />
        </n-form-item>
        <n-space justify="end">
          <n-button @click="showEdit = false">{{ t('tags.cancel') }}</n-button>
          <n-button type="primary" :loading="submitting" @click="submitEdit">{{ t('tags.confirm') }}</n-button>
        </n-space>
      </n-form>
    </n-modal>
  </div>
</template>

<style scoped>
.users-overview { display: grid; grid-template-columns: repeat(3, minmax(150px, 1fr)); gap: 1px; margin-bottom: 12px; border: 1px solid var(--line); background: var(--line); }
.users-overview > div { min-height: 84px; display: flex; flex-direction: column; justify-content: center; gap: 10px; padding: 14px 16px; background: var(--surface); }
.users-overview span { color: var(--muted); font-size: 12px; letter-spacing: .06em; text-transform: uppercase; }
.users-overview strong { color: var(--text-strong); font: 650 28px/1 var(--mono); }
:deep(.user-cell) { display: inline-flex; align-items: center; gap: 8px; }
:deep(.user-cell strong) { color: var(--text-strong); font-weight: 650; }
@media (max-width: 640px) { .users-overview { grid-template-columns: 1fr; } }
</style>
