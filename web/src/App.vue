<script setup lang="ts">
import { RouterView } from 'vue-router'
import Toasts from './components/ui/Toasts.vue'
import ConfirmHost from './components/ui/ConfirmHost.vue'
import { setUnauthorizedHandler } from './api'
import { auth } from './store/auth'
import { router } from './router'
import './store/ui'

setUnauthorizedHandler(() => {
  auth.clear()
  if (router.currentRoute.value.name !== 'login') router.push({ name: 'login' })
})
</script>

<template>
  <RouterView />
  <Toasts />
  <ConfirmHost />
</template>
