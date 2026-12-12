<script setup lang="ts">
import Toggle from './Toggle.vue'
defineProps<{ modelValue: boolean; title: string; desc?: string; disabled?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [v: boolean] }>()
</script>

<template>
  <div class="toggle-row">
    <div>
      <div class="t">{{ title }}</div>
      <div v-if="desc" class="d">{{ desc }}</div>
    </div>
    <Toggle :model-value="modelValue" :disabled="disabled" @update:model-value="emit('update:modelValue', $event)" />
  </div>
</template>
