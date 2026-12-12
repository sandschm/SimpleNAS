<script setup lang="ts">
import { ref, watch, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { apiErrorText } from '@/i18n'
import Modal from './Modal.vue'
import { Folder, ChevronRight, ArrowUp, HardDrive } from 'lucide-vue-next'

const props = defineProps<{ start?: string; mounts?: { name: string; mountpoint: string; mounted: boolean }[] }>()
const emit = defineEmits<{ close: []; pick: [path: string] }>()
const { t } = useI18n()
const path = ref(props.start || '/srv')
const parent = ref('/')
const dirs = ref<{ name: string; path: string }[]>([])
const loading = ref(false)

async function load(p: string) {
  loading.value = true
  try {
    const r = await api.get(`/storage/browse?path=${encodeURIComponent(p)}`)
    path.value = r.path
    parent.value = r.parent
    dirs.value = r.dirs
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    loading.value = false
  }
}
onMounted(() => load(path.value))
watch(() => props.start, (s) => s && load(s))
const crumbs = () => {
  const parts = path.value.split('/').filter(Boolean)
  return parts.map((p, i) => ({ name: p, path: '/' + parts.slice(0, i + 1).join('/') }))
}
</script>

<template>
  <Modal :title="t('shares.pathPicker')" @close="emit('close')">
    <div v-if="mounts?.length" class="chip-list">
      <button v-for="m in mounts.filter((x) => x.mounted)" :key="m.mountpoint" class="btn sm soft" @click="load(m.mountpoint)"><HardDrive />{{ m.name }}</button>
    </div>
    <div class="crumbs">
      <button @click="load('/')">/</button>
      <template v-for="c in crumbs()" :key="c.path"><ChevronRight /><button @click="load(c.path)">{{ c.name }}</button></template>
    </div>
    <div class="card pad-0" style="max-height: 40vh; overflow: auto">
      <div v-if="path !== '/'" class="list-item" style="cursor: pointer; padding-left: 1rem" @click="load(parent)"><ArrowUp width="16" height="16" /> {{ t('shares.parent') }}</div>
      <div v-for="d in dirs" :key="d.path" class="list-item" style="cursor: pointer; padding-left: 1rem" @click="load(d.path)">
        <Folder width="16" height="16" style="color: var(--accent)" /> {{ d.name }}
      </div>
      <div v-if="!dirs.length && !loading" class="empty small">{{ t('files.empty') }}</div>
    </div>
    <template #footer>
      <code class="grow truncate">{{ path }}</code>
      <button class="btn" @click="emit('close')">{{ t('common.cancel') }}</button>
      <button class="btn primary" @click="emit('pick', path)">{{ t('shares.pickHere') }}</button>
    </template>
  </Modal>
</template>
