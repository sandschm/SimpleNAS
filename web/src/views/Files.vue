<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText, currentLocale } from '@/i18n'
import { fmtBytes, fmtDate, fileIcon } from '@/utils'
import Modal from '@/components/ui/Modal.vue'
import { Folder, File, FileImage, FileVideoCamera, FileMusic, FileArchive, FileText, House, Share2, Upload, FolderPlus, RefreshCw, Download, Pencil, Trash2, ChevronRight, Lock, FolderOpen } from 'lucide-vue-next'

const { t } = useI18n()
const roots = ref<any[]>([])
const root = ref<any>(null)
const path = ref('')
const entries = ref<any[]>([])
const loading = ref(false)
const selected = ref<Set<string>>(new Set())
const over = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)
const dlg = reactive({ kind: '' as '' | 'mkdir' | 'rename', value: '', target: '', busy: false })
const icons: Record<string, any> = { folder: Folder, image: FileImage, video: FileVideoCamera, audio: FileMusic, archive: FileArchive, doc: FileText, file: File }

async function loadRoots() {
  try {
    roots.value = await api.get('/files/roots')
    if (!root.value && roots.value.length) root.value = roots.value[0]
  } catch (e) { toast.error(apiErrorText(e)) }
}
async function list() {
  if (!root.value) return
  loading.value = true
  selected.value = new Set()
  try {
    entries.value = await api.get(`/files/list?root=${encodeURIComponent(root.value.id)}&path=${encodeURIComponent(path.value)}`)
  } catch (e) {
    toast.error(apiErrorText(e))
    if (path.value) { path.value = ''; await list() }
  } finally { loading.value = false }
}
onMounted(async () => { await loadRoots(); await list() })
watch(root, () => { path.value = ''; list() })

const crumbs = computed(() => { const parts = path.value.split('/').filter(Boolean); return parts.map((p, i) => ({ name: p, path: parts.slice(0, i + 1).join('/') })) })
const writable = computed(() => !!root.value?.writable)
function join(a: string, b: string) { return a ? a + '/' + b : b }
const previewable = ['jpg', 'jpeg', 'png', 'gif', 'webp', 'bmp', 'avif', 'mp4', 'webm', 'mov', 'm4v', 'mp3', 'flac', 'wav', 'ogg', 'm4a', 'aac', 'pdf', 'txt', 'log', 'md']
function open(e: any) {
  if (e.is_dir) { path.value = join(path.value, e.name); list(); return }
  const ext = e.name.split('.').pop()?.toLowerCase() || ''
  if (previewable.includes(ext)) window.open(dlUrl(e.name, true), '_blank')
  else location.href = dlUrl(e.name)
}
function dlUrl(name: string, inline = false) { return api.url(`/files/download?root=${encodeURIComponent(root.value.id)}&path=${encodeURIComponent(join(path.value, name))}${inline ? '&inline=1' : ''}`) }
function toggle(name: string) { const s = new Set(selected.value); s.has(name) ? s.delete(name) : s.add(name); selected.value = s }
function toggleAll() { selected.value = selected.value.size === entries.value.length ? new Set() : new Set(entries.value.map((e) => e.name)) }

async function upload(files: FileList | File[]) {
  if (!files.length || !writable.value) return
  const fd = new FormData()
  for (const f of Array.from(files)) fd.append('file', f, f.name)
  try {
    const r = await api.post(`/files/upload?root=${encodeURIComponent(root.value.id)}&path=${encodeURIComponent(path.value)}`, fd)
    toast.success(t('files.uploaded', { n: r.uploaded.length }))
    await list()
  } catch (e) { toast.error(apiErrorText(e)) }
}
function onDrop(ev: DragEvent) { over.value = false; if (ev.dataTransfer?.files) upload(ev.dataTransfer.files) }
async function submitDlg() {
  dlg.busy = true
  try {
    if (dlg.kind === 'mkdir') await api.post('/files/mkdir', { root: root.value.id, path: join(path.value, dlg.value) })
    else await api.post('/files/rename', { root: root.value.id, from: join(path.value, dlg.target), to: join(path.value, dlg.value) })
    dlg.kind = ''
    await list()
  } catch (e) { toast.error(apiErrorText(e)) } finally { dlg.busy = false }
}
async function remove(names: string[]) {
  const r = await confirmDialog({ title: t('common.delete'), message: t('files.deleteConfirm', { n: names.length }), danger: true, confirmText: t('common.delete') })
  if (!r.ok) return
  try {
    await api.post('/files/delete', { root: root.value.id, paths: names.map((n) => join(path.value, n)) })
    await list()
  } catch (e) { toast.error(apiErrorText(e)) }
}
</script>

<template>
  <div class="grid" style="grid-template-columns: 240px 1fr; align-items: start">
    <div class="card pad-0">
      <div class="label" style="padding: 0.8rem 1rem 0.3rem">{{ t('files.roots') }}</div>
      <div v-for="r in roots" :key="r.id" class="list-item" style="cursor: pointer; padding: 0.6rem 1rem" :style="root?.id === r.id ? 'background: var(--accent-soft); color: var(--accent-text); font-weight: 600' : ''" @click="root = r">
        <House v-if="r.kind === 'home'" width="16" height="16" /><Share2 v-else width="16" height="16" />
        <span class="grow truncate">{{ r.name }}</span>
        <Lock v-if="!r.writable" width="13" height="13" class="muted" :title="t('files.readOnlyHint')" />
      </div>
      <div v-if="!roots.length" class="empty small">{{ t('files.noRoots') }}</div>
    </div>

    <div class="card pad-0" @dragover.prevent="over = writable" @dragleave="over = false" @drop.prevent="onDrop" :class="{ over }">
      <div class="flex between flex-wrap" style="padding: 0.8rem 1rem; border-bottom: 1px solid var(--border)">
        <div class="crumbs">
          <button @click="path = ''; list()">{{ root?.name || '…' }}</button>
          <template v-for="c in crumbs" :key="c.path"><ChevronRight /><button @click="path = c.path; list()">{{ c.name }}</button></template>
        </div>
        <div class="flex">
          <span v-if="selected.size" class="small muted">{{ t('files.selected', { n: selected.size }) }}</span>
          <button v-if="selected.size && writable" class="btn sm danger-text" @click="remove([...selected])"><Trash2 /> {{ t('common.delete') }}</button>
          <button class="btn sm icon ghost" @click="list"><RefreshCw /></button>
          <template v-if="writable">
            <button class="btn sm" @click="dlg.kind = 'mkdir'; dlg.value = ''"><FolderPlus /> {{ t('files.newFolder') }}</button>
            <button class="btn sm primary" @click="fileInput?.click()"><Upload /> {{ t('files.upload') }}</button>
            <input ref="fileInput" type="file" multiple style="display: none" @change="(e: any) => { upload(e.target.files); e.target.value = '' }" />
          </template>
          <span v-else class="badge"><Lock /> {{ t('files.readOnlyHint') }}</span>
        </div>
      </div>
      <table class="tbl">
        <thead><tr><th style="width: 32px"><input type="checkbox" :checked="entries.length > 0 && selected.size === entries.length" @change="toggleAll" /></th><th>{{ t('common.name') }}</th><th class="right">{{ t('common.size') }}</th><th>{{ t('files.modified') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="e in entries" :key="e.name" :class="{ selected: selected.has(e.name) }">
            <td><input type="checkbox" :checked="selected.has(e.name)" @change="toggle(e.name)" /></td>
            <td><a href="#" class="flex" style="color: inherit" @click.prevent="open(e)"><component :is="icons[fileIcon(e.name, e.is_dir)]" width="18" height="18" :style="e.is_dir ? 'color: var(--accent)' : 'color: var(--muted)'" /> <span class="truncate">{{ e.name }}</span></a></td>
            <td class="right small muted nowrap">{{ e.is_dir ? '–' : fmtBytes(e.size) }}</td>
            <td class="small muted nowrap">{{ fmtDate(e.mtime, currentLocale()) }}</td>
            <td class="actions">
              <a class="btn sm icon ghost" :href="dlUrl(e.name)" :title="t('files.download')"><Download /></a>
              <button v-if="writable" class="btn sm icon ghost" :title="t('files.rename')" @click="dlg.kind = 'rename'; dlg.target = e.name; dlg.value = e.name"><Pencil /></button>
              <button v-if="writable" class="btn sm icon ghost danger-text" @click="remove([e.name])"><Trash2 /></button>
            </td>
          </tr>
          <tr v-if="!entries.length && !loading"><td colspan="5" class="empty"><FolderOpen /><div>{{ t('files.empty') }}</div><div v-if="writable" class="small">{{ t('files.dropHint') }}</div></td></tr>
        </tbody>
      </table>
    </div>
  </div>
  <Modal v-if="dlg.kind" :title="dlg.kind === 'mkdir' ? t('files.newFolder') : t('files.rename')" size="sm" @close="dlg.kind = ''">
    <form id="fdlg" @submit.prevent="submitDlg"><div class="field"><label>{{ dlg.kind === 'mkdir' ? t('files.folderName') : t('files.newName') }}</label><input v-model="dlg.value" type="text" required autofocus /></div></form>
    <template #footer><button class="btn" @click="dlg.kind = ''">{{ t('common.cancel') }}</button><button class="btn primary" type="submit" form="fdlg" :disabled="dlg.busy">{{ t('common.ok') }}</button></template>
  </Modal>
</template>

<style scoped>
.over { outline: 2px dashed var(--accent); outline-offset: -4px; }
@media (max-width: 800px) { .grid { grid-template-columns: 1fr !important; } }
</style>
