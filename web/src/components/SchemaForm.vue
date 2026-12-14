<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { isPlaceholder, localize, validate, type FieldSpec, type FieldOption, type Values } from '@/lib/schemaForm'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import PathPicker from '@/components/ui/PathPicker.vue'
import { Eye, EyeOff, FolderSearch } from 'lucide-vue-next'

const props = defineProps<{
  fields: FieldSpec[]
  modelValue: Values
  /** Extra errors keyed by field (i18n key or literal text), e.g. from the backend. */
  errors?: Record<string, string>
  disabled?: boolean
  /** Show validation messages for every field, not only touched ones (set after a failed save). */
  showAllErrors?: boolean
  /** Known values per string field, offered as a datalist (e.g. compose project names); free text stays possible. */
  suggestions?: Record<string, string[]>
}>()
const emit = defineEmits<{ 'update:modelValue': [v: Values] }>()
const { t, te, locale } = useI18n()

const touched = reactive(new Set<string>())
const uid = Math.random().toString(36).slice(2, 8)
function listId(key: string): string | undefined {
  return props.suggestions?.[key]?.length ? `sf-${uid}-${key}` : undefined
}
const revealed = reactive(new Set<string>())
const picker = ref<string | null>(null)
const shares = ref<{ id: string; name: string; path?: string }[]>([])
const mounts = ref<{ id: string; name: string; mountpoint: string; mounted: boolean }[]>([])

const needsShares = computed(() => props.fields.some((f) => f.type === 'share'))
const needsMounts = computed(() => props.fields.some((f) => f.type === 'mount' || f.type === 'path'))
onMounted(async () => {
  try {
    if (needsShares.value) shares.value = await api.get('/shares')
    if (needsMounts.value) mounts.value = await api.get('/storage/mounts')
  } catch {
    /* the lists are a convenience; the fields still work as plain inputs */
  }
})

const localErrors = computed(() => validate(props.fields, props.modelValue || {}))
function params(key: string) {
  const f = props.fields.find((x) => x.key === key)
  return { min: f?.min, max: f?.max }
}
function errorFor(key: string): string {
  const ext = props.errors?.[key]
  if (ext) return te(ext) ? t(ext, params(key)) : ext
  if (!props.showAllErrors && !touched.has(key)) return ''
  const k = localErrors.value[key]
  return k ? t(k, params(key)) : ''
}
function val(key: string): unknown {
  return props.modelValue?.[key]
}
function str(key: string): string {
  const v = val(key)
  return v === undefined || v === null ? '' : String(v)
}
function set(key: string, value: unknown) {
  touched.add(key)
  emit('update:modelValue', { ...(props.modelValue || {}), [key]: value })
}
function onInput(key: string, e: Event) {
  set(key, (e.target as HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement).value)
}
function label(f: FieldSpec) {
  return localize(f.label, locale.value, f.key)
}
function help(f: FieldSpec) {
  return localize(f.help, locale.value)
}
function optLabel(o: FieldOption) {
  return localize(o.label, locale.value, String(o.value))
}
function wide(f: FieldSpec) {
  return f.type === 'text' || f.type === 'path'
}
function toggleReveal(key: string) {
  if (revealed.has(key)) revealed.delete(key)
  else revealed.add(key)
}
function pick(p: string) {
  if (picker.value) set(picker.value, p)
  picker.value = null
}
</script>

<template>
  <div class="form-grid">
    <template v-for="f in fields" :key="f.key">
      <ToggleRow v-if="f.type === 'bool'" class="span-2" :model-value="!!val(f.key)" :title="label(f)" :desc="help(f)" :disabled="disabled"
        @update:model-value="set(f.key, $event)" />
      <div v-else class="field" :class="{ 'span-2': wide(f) }">
        <label>{{ label(f) }} <span v-if="f.required" class="danger-text" :title="t('common.required')">*</span></label>

        <div v-if="f.type === 'password'" class="flex">
          <input :type="revealed.has(f.key) ? 'text' : 'password'" class="grow" :value="str(f.key)" autocomplete="new-password" :disabled="disabled"
            @input="onInput(f.key, $event)" @blur="touched.add(f.key)" />
          <button type="button" class="btn icon ghost" :title="revealed.has(f.key) ? t('plugins.hidePassword') : t('plugins.showPassword')" @click="toggleReveal(f.key)">
            <EyeOff v-if="revealed.has(f.key)" /><Eye v-else />
          </button>
        </div>

        <input v-else-if="f.type === 'int'" type="number" step="1" :min="f.min" :max="f.max" :value="str(f.key)" :disabled="disabled"
          @input="onInput(f.key, $event)" @blur="touched.add(f.key)" />

        <select v-else-if="f.type === 'select'" :value="str(f.key)" :disabled="disabled" @change="onInput(f.key, $event)" @blur="touched.add(f.key)">
          <option value="">{{ t('common.select') }}</option>
          <option v-for="o in f.options || []" :key="String(o.value)" :value="o.value">{{ optLabel(o) }}</option>
        </select>

        <select v-else-if="f.type === 'share'" :value="str(f.key)" :disabled="disabled" @change="onInput(f.key, $event)" @blur="touched.add(f.key)">
          <option value="">{{ t('common.select') }}</option>
          <option v-if="str(f.key) && !shares.some((s) => s.id === str(f.key))" :value="str(f.key)">{{ str(f.key) }}</option>
          <option v-for="s in shares" :key="s.id" :value="s.id">{{ s.name }}</option>
        </select>

        <select v-else-if="f.type === 'mount'" :value="str(f.key)" :disabled="disabled" @change="onInput(f.key, $event)" @blur="touched.add(f.key)">
          <option value="">{{ t('common.select') }}</option>
          <option v-if="str(f.key) && !mounts.some((m) => m.id === str(f.key))" :value="str(f.key)">{{ str(f.key) }}</option>
          <option v-for="m in mounts" :key="m.id" :value="m.id">{{ m.name }} ({{ m.mountpoint }})</option>
        </select>

        <div v-else-if="f.type === 'path'" class="flex">
          <input type="text" class="grow mono" :value="str(f.key)" :disabled="disabled" placeholder="/…" @input="onInput(f.key, $event)" @blur="touched.add(f.key)" />
          <button type="button" class="btn" :disabled="disabled" @click="picker = f.key"><FolderSearch /> {{ t('plugins.browse') }}</button>
        </div>

        <textarea v-else-if="f.type === 'text'" :value="str(f.key)" :disabled="disabled" @input="onInput(f.key, $event)" @blur="touched.add(f.key)" />

        <input v-else type="text" :value="str(f.key)" :disabled="disabled" :list="listId(f.key)" @input="onInput(f.key, $event)" @blur="touched.add(f.key)" />
        <datalist v-if="listId(f.key)" :id="listId(f.key)"><option v-for="s in suggestions![f.key]" :key="s" :value="s" /></datalist>

        <span v-if="errorFor(f.key)" class="hint danger-text">{{ errorFor(f.key) }}</span>
        <span v-else-if="f.type === 'password' && isPlaceholder(val(f.key))" class="hint">{{ t('plugins.secretKept') }}</span>
        <span v-else-if="help(f)" class="hint">{{ help(f) }}</span>
      </div>
    </template>
  </div>
  <PathPicker v-if="picker" :start="str(picker) || undefined" :mounts="mounts" @close="picker = null" @pick="pick" />
</template>
