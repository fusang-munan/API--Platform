<script setup lang="ts">
import { watch } from 'vue'
import { useRouter } from 'vue-router'
import { useAuthStore } from './store/auth'
import ToastViewport from './components/ToastViewport.vue'
import AppBootLoader from './components/AppBootLoader.vue'
import NetworkLoadingLayer from './components/NetworkLoadingLayer.vue'

const auth = useAuthStore()
const router = useRouter()
watch(() => auth.isAuthenticated, authenticated => {
  if (!authenticated && auth.ready && !router.currentRoute.value.meta.public) void router.replace('/login')
})
</script>

<template><RouterView v-slot="{Component,route}"><Transition name="app-route" mode="out-in"><AppBootLoader v-if="!route.meta.public && !auth.isAuthenticated" key="boot"/><component :is="Component" v-else :key="String(route.name||route.path)"/></Transition></RouterView><NetworkLoadingLayer/><ToastViewport/></template>
