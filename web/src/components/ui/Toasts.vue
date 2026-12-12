<script setup lang="ts">
import { toast, dismiss } from '@/composables/toast'
import { CircleCheck, TriangleAlert, Info, CircleX } from 'lucide-vue-next'
const icons = { success: CircleCheck, error: CircleX, info: Info, warning: TriangleAlert }
</script>

<template>
  <div class="toasts">
    <div v-for="t in toast.items" :key="t.id" class="toast" :class="t.kind">
      <component :is="icons[t.kind]" width="18" height="18" style="flex: none; margin-top: 1px" />
      <span style="white-space: pre-wrap">{{ t.text }}</span>
      <button @click="dismiss(t.id)" aria-label="dismiss">×</button>
    </div>
  </div>
</template>
