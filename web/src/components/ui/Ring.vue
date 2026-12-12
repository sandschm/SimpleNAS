<script setup lang="ts">
import { computed } from 'vue'
const props = withDefaults(defineProps<{ value: number; size?: number; stroke?: number; color?: string }>(), { size: 64, stroke: 7 })
const r = computed(() => (props.size - props.stroke) / 2)
const c = computed(() => 2 * Math.PI * r.value)
const off = computed(() => c.value * (1 - Math.min(100, Math.max(0, props.value)) / 100))
const col = computed(() => props.color || (props.value > 90 ? 'var(--danger)' : props.value > 75 ? 'var(--warn)' : 'var(--accent)'))
</script>

<template>
  <svg :width="size" :height="size" :viewBox="`0 0 ${size} ${size}`" class="ring">
    <circle :cx="size / 2" :cy="size / 2" :r="r" fill="none" stroke="var(--surface-3)" :stroke-width="stroke" />
    <circle :cx="size / 2" :cy="size / 2" :r="r" fill="none" :stroke="col" :stroke-width="stroke" stroke-linecap="round"
      :stroke-dasharray="c" :stroke-dashoffset="off" :transform="`rotate(-90 ${size / 2} ${size / 2})`" style="transition: stroke-dashoffset 0.5s" />
    <text :x="size / 2" :y="size / 2 + 1" text-anchor="middle" dominant-baseline="middle" font-size="13" font-weight="700" fill="var(--text)">{{ Math.round(value) }}%</text>
  </svg>
</template>
