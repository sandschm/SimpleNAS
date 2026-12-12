<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { confirmState, resolveConfirm } from '@/composables/confirm'
import Modal from './Modal.vue'
import { TriangleAlert } from 'lucide-vue-next'

const { t } = useI18n()
const typed = ref('')
const checked = ref(false)
watch(() => confirmState.current, () => { typed.value = ''; checked.value = false })
</script>

<template>
  <Modal v-if="confirmState.current" :title="confirmState.current.title" size="sm" @close="resolveConfirm(false)">
    <div v-if="confirmState.current.danger" class="alert danger"><TriangleAlert /><span>{{ confirmState.current.message }}</span></div>
    <p v-else-if="confirmState.current.message" style="white-space: pre-wrap">{{ confirmState.current.message }}</p>
    <div v-if="confirmState.current.typeToConfirm" class="field">
      <label>{{ t('common.typeToConfirm', { text: confirmState.current.typeToConfirm }) }}</label>
      <input v-model="typed" type="text" autofocus />
    </div>
    <label v-if="confirmState.current.checkbox" class="check">
      <input v-model="checked" type="checkbox" /> {{ confirmState.current.checkbox }}
    </label>
    <template #footer>
      <button class="btn" @click="resolveConfirm(false)">{{ confirmState.current.cancelText || t('common.cancel') }}</button>
      <button class="btn" :class="confirmState.current.danger ? 'danger' : 'primary'"
        :disabled="!!confirmState.current.typeToConfirm && typed !== confirmState.current.typeToConfirm"
        @click="resolveConfirm(true, checked)">{{ confirmState.current.confirmText || t('common.confirm') }}</button>
    </template>
  </Modal>
</template>
