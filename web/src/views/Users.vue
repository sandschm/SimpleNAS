<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText } from '@/i18n'
import { auth } from '@/store/auth'
import { fmtDate } from '@/utils'
import { currentLocale } from '@/i18n'
import Modal from '@/components/ui/Modal.vue'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import { Plus, Pencil, Trash2, KeyRound, Shield, Terminal, Container, LogIn, Ban, Users, UsersRound } from 'lucide-vue-next'

const { t } = useI18n()
const route = useRoute()
const tab = ref<'users' | 'groups'>('users')
const users = ref<any[]>([])
const groups = ref<any[]>([])
const loading = ref(false)
const search = ref('')

async function load() {
  loading.value = true
  try {
    ;[users.value, groups.value] = await Promise.all([api.get('/users'), api.get('/groups')])
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    loading.value = false
  }
}
onMounted(async () => {
  await load()
  if (route.query.new) openUser()
})

const filtered = computed(() => {
  const q = search.value.toLowerCase()
  return users.value.filter((u) => !q || u.username.includes(q) || u.display_name?.toLowerCase().includes(q) || u.email?.toLowerCase().includes(q))
})
const customGroups = computed(() => groups.value.filter((g) => !g.builtin))

// ---- user editor
const editor = reactive({ open: false, editing: '' as string, busy: false, repeat: '' })
const form = reactive({ username: '', display_name: '', email: '', password: '', groups: [] as string[], admin: false, sudo: false, docker: false, local_login: true, disabled: false })

function openUser(u?: any) {
  editor.editing = u?.username || ''
  editor.repeat = ''
  Object.assign(form, {
    username: u?.username || '', display_name: u?.display_name || '', email: u?.email || '', password: '',
    groups: (u?.groups || []).filter((g: string) => customGroups.value.some((c) => c.name === g)),
    admin: !!u?.admin, sudo: !!u?.sudo, docker: !!u?.docker, local_login: u ? !!u.local_login : true, disabled: !!u?.disabled,
  })
  editor.open = true
}
const isSelf = computed(() => !auth.user?.local && editor.editing === auth.user?.username)
async function saveUser() {
  if (form.password && form.password !== editor.repeat) return toast.error(t('common.passwordMismatch'))
  editor.busy = true
  try {
    const body: any = { ...form }
    if (!body.password) delete body.password
    if (editor.editing) {
      delete body.username
      await api.put(`/users/${encodeURIComponent(editor.editing)}`, body)
      toast.success(t('users.updated', { name: editor.editing }))
    } else {
      const r = await api.post('/users', body)
      if (r.warning) toast.warning(t('users.homeWarning', { msg: r.warning }))
      else toast.success(t('users.created', { name: form.username }))
    }
    editor.open = false
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    editor.busy = false
  }
}
async function removeUser(u: any) {
  const r = await confirmDialog({ title: t('users.deleteUser'), message: t('users.deleteConfirm', { name: u.username }), danger: true, confirmText: t('common.delete'), checkbox: t('users.deleteHome') })
  if (!r.ok) return
  try {
    await api.del(`/users/${encodeURIComponent(u.username)}?delete_home=${r.checked ? 1 : 0}`)
    toast.success(t('users.deleted', { name: u.username }))
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}

// ---- password
const pw = reactive({ open: false, user: '', a: '', b: '', busy: false })
function openPw(u: any) { Object.assign(pw, { open: true, user: u.username, a: '', b: '' }) }
async function savePw() {
  if (pw.a !== pw.b) return toast.error(t('common.passwordMismatch'))
  pw.busy = true
  try {
    await api.post(`/users/${encodeURIComponent(pw.user)}/password`, { password: pw.a })
    toast.success(t('common.saved'))
    pw.open = false
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    pw.busy = false
  }
}

// ---- groups
const gEditor = reactive({ open: false, editing: '', busy: false })
const gForm = reactive({ name: '', description: '', members: [] as string[] })
function openGroup(g?: any) {
  gEditor.editing = g?.name || ''
  Object.assign(gForm, { name: g?.name || '', description: g?.description || '', members: [...(g?.members || [])] })
  gEditor.open = true
}
async function saveGroup() {
  gEditor.busy = true
  try {
    if (gEditor.editing) await api.put(`/groups/${encodeURIComponent(gEditor.editing)}`, { name: gEditor.editing, description: gForm.description, members: gForm.members })
    else await api.post('/groups', { ...gForm })
    toast.success(t('common.saved'))
    gEditor.open = false
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    gEditor.busy = false
  }
}
async function removeGroup(g: any) {
  const r = await confirmDialog({ title: t('users.deleteGroup'), message: t('users.deleteGroupConfirm', { name: g.name }), danger: true, confirmText: t('common.delete') })
  if (!r.ok) return
  try {
    await api.del(`/groups/${encodeURIComponent(g.name)}`)
    toast.success(t('common.deleted'))
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}
function toggleIn(list: string[], v: string) {
  const i = list.indexOf(v)
  if (i >= 0) list.splice(i, 1)
  else list.push(v)
}
</script>

<template>
  <div class="flex between flex-wrap">
    <div class="tabs">
      <button :class="{ active: tab === 'users' }" @click="tab = 'users'">{{ t('users.tabUsers') }} ({{ users.length }})</button>
      <button :class="{ active: tab === 'groups' }" @click="tab = 'groups'">{{ t('users.tabGroups') }} ({{ groups.length }})</button>
    </div>
    <div class="flex">
      <input v-if="tab === 'users'" v-model="search" type="search" :placeholder="t('common.search')" style="width: 220px" />
      <button v-if="tab === 'users'" class="btn primary" @click="openUser()"><Plus /> {{ t('users.newUser') }}</button>
      <button v-else class="btn primary" @click="openGroup()"><Plus /> {{ t('users.newGroup') }}</button>
    </div>
  </div>

  <div v-if="tab === 'users'" class="card pad-0">
    <table class="tbl">
      <thead><tr><th>{{ t('users.username') }}</th><th>{{ t('users.displayName') }}</th><th>{{ t('users.flags') }}</th><th>{{ t('users.groups') }}</th><th>{{ t('users.home') }}</th><th></th></tr></thead>
      <tbody>
        <tr v-for="u in filtered" :key="u.username">
          <td><div class="bold">{{ u.username }}</div><div class="xs muted">UID {{ u.uid }}</div></td>
          <td><div>{{ u.display_name }}</div><div class="xs muted">{{ u.email }}</div></td>
          <td>
            <div class="chip-list">
              <span v-if="u.disabled" class="badge danger"><Ban /> {{ t('common.disabled') }}</span>
              <span v-if="u.admin" class="badge accent"><Shield /> {{ t('users.admin') }}</span>
              <span v-if="u.sudo" class="badge warn"><Terminal /> sudo</span>
              <span v-if="u.docker" class="badge"><Container /> Docker</span>
              <span v-if="u.local_login" class="badge success"><LogIn /> {{ t('users.localLogin') }}</span>
              <span v-if="!u.smb_password" class="badge warn" :title="t('users.noSmbPasswordHint')"><KeyRound /> {{ t('users.noSmbPassword') }}</span>
            </div>
          </td>
          <td><div class="chip-list"><span v-for="g in u.groups.filter((x: string) => customGroups.some((c) => c.name === x))" :key="g" class="badge">{{ g }}</span></div></td>
          <td class="small mono">{{ u.home }}</td>
          <td class="actions">
            <button class="btn sm icon ghost" :title="t('users.setPassword')" @click="openPw(u)"><KeyRound /></button>
            <button class="btn sm icon ghost" :title="t('common.edit')" @click="openUser(u)"><Pencil /></button>
            <button class="btn sm icon ghost danger-text" :title="t('common.delete')" :disabled="!auth.user?.local && u.username === auth.user?.username" @click="removeUser(u)"><Trash2 /></button>
          </td>
        </tr>
        <tr v-if="!filtered.length && !loading"><td colspan="6" class="empty"><Users /><div>{{ t('common.noData') }}</div></td></tr>
      </tbody>
    </table>
  </div>

  <div v-else class="card pad-0">
    <table class="tbl">
      <thead><tr><th>{{ t('users.groupName') }}</th><th>{{ t('users.gid') }}</th><th>{{ t('common.description') }}</th><th>{{ t('users.members') }}</th><th></th></tr></thead>
      <tbody>
        <tr v-for="g in groups" :key="g.name">
          <td><span class="bold">{{ g.name }}</span> <span v-if="g.builtin" class="badge accent">{{ t('users.builtin') }}</span></td>
          <td class="mono small">{{ g.gid }}</td>
          <td class="small">{{ g.description }}</td>
          <td><div class="chip-list"><span v-for="m in g.members" :key="m" class="badge">{{ m }}</span><span v-if="!g.members.length" class="muted small">{{ t('users.noMembers') }}</span></div></td>
          <td class="actions">
            <button class="btn sm icon ghost" @click="openGroup(g)"><Pencil /></button>
            <button class="btn sm icon ghost danger-text" :disabled="g.builtin" @click="removeGroup(g)"><Trash2 /></button>
          </td>
        </tr>
        <tr v-if="!groups.length && !loading"><td colspan="5" class="empty"><UsersRound /><div>{{ t('common.noData') }}</div></td></tr>
      </tbody>
    </table>
  </div>

  <!-- user editor -->
  <Modal v-if="editor.open" :title="editor.editing ? t('users.editUser') : t('users.newUser')" @close="editor.open = false">
    <form id="userform" class="col gap-2" @submit.prevent="saveUser">
      <div class="form-grid">
        <div class="field"><label>{{ t('users.username') }}</label><input v-model="form.username" type="text" :disabled="!!editor.editing" required pattern="[a-z_][a-z0-9_.\-]{0,31}" /><span class="hint">{{ t('users.usernameHint') }}</span></div>
        <div class="field"><label>{{ t('users.displayName') }}</label><input v-model="form.display_name" type="text" /></div>
        <div class="field"><label>{{ t('users.email') }} <span class="muted">({{ t('common.optional') }})</span></label><input v-model="form.email" type="email" /></div>
        <div class="field"><label>{{ editor.editing ? t('common.newPassword') : t('common.password') }} <span v-if="editor.editing" class="muted">({{ t('common.optional') }})</span></label><input v-model="form.password" type="password" :required="!editor.editing" minlength="8" autocomplete="new-password" /><span class="hint">{{ t('common.minChars', { n: 8 }) }}</span></div>
        <div class="field"><label>{{ t('common.repeatPassword') }}</label><input v-model="editor.repeat" type="password" :required="!!form.password" autocomplete="new-password" /></div>
      </div>
      <div>
        <div class="label mb-1">{{ t('users.flags') }}</div>
        <div v-if="isSelf" class="alert info small">{{ t('users.selfProtect') }}</div>
        <ToggleRow v-model="form.admin" :title="t('users.admin')" :desc="t('users.adminHint')" :disabled="isSelf" />
        <ToggleRow v-model="form.sudo" :title="t('users.sudo')" :desc="t('users.sudoHint')" />
        <ToggleRow v-model="form.docker" :title="t('users.docker')" :desc="t('users.dockerHint')" />
        <ToggleRow v-model="form.local_login" :title="t('users.localLogin')" :desc="t('users.localLoginHint')" />
        <ToggleRow v-model="form.disabled" :title="t('common.disabled')" :desc="t('users.disabledHint')" :disabled="isSelf" />
      </div>
      <div>
        <div class="label mb-1">{{ t('users.groups') }}</div>
        <div class="chip-list" v-if="customGroups.length">
          <label v-for="g in customGroups" :key="g.name" class="check"><input type="checkbox" :checked="form.groups.includes(g.name)" @change="toggleIn(form.groups, g.name)" /> {{ g.name }}</label>
        </div>
        <div v-else class="muted small">{{ t('users.noGroups') }}</div>
      </div>
    </form>
    <template #footer>
      <button class="btn" type="button" @click="editor.open = false">{{ t('common.cancel') }}</button>
      <button class="btn primary" type="submit" form="userform" :disabled="editor.busy">{{ t('common.save') }}</button>
    </template>
  </Modal>

  <Modal v-if="pw.open" :title="t('users.setPasswordFor', { name: pw.user })" size="sm" @close="pw.open = false">
    <form id="pwform" class="col gap-2" @submit.prevent="savePw">
      <div class="field"><label>{{ t('common.newPassword') }}</label><input v-model="pw.a" type="password" minlength="8" required autocomplete="new-password" /></div>
      <div class="field"><label>{{ t('common.repeatPassword') }}</label><input v-model="pw.b" type="password" required autocomplete="new-password" /></div>
    </form>
    <template #footer>
      <button class="btn" @click="pw.open = false">{{ t('common.cancel') }}</button>
      <button class="btn primary" type="submit" form="pwform" :disabled="pw.busy">{{ t('common.save') }}</button>
    </template>
  </Modal>

  <Modal v-if="gEditor.open" :title="gEditor.editing ? t('users.editGroup') : t('users.newGroup')" @close="gEditor.open = false">
    <form id="gform" class="col gap-2" @submit.prevent="saveGroup">
      <div class="form-grid">
        <div class="field"><label>{{ t('users.groupName') }}</label><input v-model="gForm.name" type="text" :disabled="!!gEditor.editing" required pattern="[a-z_][a-z0-9_.\-]{0,31}" /></div>
        <div class="field"><label>{{ t('common.description') }}</label><input v-model="gForm.description" type="text" /></div>
      </div>
      <div>
        <div class="label mb-1">{{ t('users.members') }}</div>
        <div class="chip-list">
          <label v-for="u in users" :key="u.username" class="check"><input type="checkbox" :checked="gForm.members.includes(u.username)" @change="toggleIn(gForm.members, u.username)" /> {{ u.username }}</label>
        </div>
      </div>
    </form>
    <template #footer>
      <button class="btn" @click="gEditor.open = false">{{ t('common.cancel') }}</button>
      <button class="btn primary" type="submit" form="gform" :disabled="gEditor.busy">{{ t('common.save') }}</button>
    </template>
  </Modal>
</template>
