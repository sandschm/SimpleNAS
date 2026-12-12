<script setup lang="ts">
defineProps<{ modelValue: boolean; disabled?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [v: boolean] }>()
</script>

<template>
  <button type="button" class="toggle" :class="{ on: modelValue }" :disabled="disabled" role="switch" :aria-checked="modelValue"
    @click="emit('update:modelValue', !modelValue)" />
</template>
