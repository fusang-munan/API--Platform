<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { authAPI } from '../../api/auth'
import { apiErrorMessage } from '../../api/client'
import AuthShell from '../../components/AuthShell.vue'
import LoadingButton from '../../components/LoadingButton.vue'
import { useAuthStore } from '../../store/auth'
import { useToast } from '../../composables/useToast'
import { isPasswordValid } from '../../utils/passwordPolicy'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const toast = useToast()
const token = computed(() => new URLSearchParams(route.hash.slice(1)).get('token') ?? '')
const form = reactive({ name: '', password: '', confirm: '' })
const error = ref('')
const pending = ref(false)
const activated = ref(false)

async function submit() {
  if (pending.value || !token.value) return
  error.value = ''
  if (!isPasswordValid(form.password)) {
    error.value = '密码至少需要 8 位，并包含字母和数字'
    return
  }
  if (form.password !== form.confirm) {
    error.value = '两次输入的密码不一致'
    return
  }
  pending.value = true
  try {
    await authAPI.activateTeacher({ token: token.value, name: form.name, password: form.password })
    activated.value = true
    form.password = ''
    form.confirm = ''
    if (auth.isAuthenticated) {
      await router.replace({ path: '/activate-teacher' })
    } else {
      toast.success('导师账号已激活，请登录')
      await router.replace('/login')
    }
  } catch (cause) {
    error.value = apiErrorMessage(cause, '暂时无法激活，请稍后重试')
  } finally {
    pending.value = false
  }
}
</script>

<template>
  <AuthShell>
    <section class="auth-card panel">
      <RouterLink :to="auth.isAuthenticated ? '/' : '/login'">{{ auth.isAuthenticated ? '返回工作区' : '返回登录' }}</RouterLink>
      <h1>激活导师账号</h1>
      <p v-if="activated" role="status">导师账号已激活。退出当前账号后即可登录新账号。</p>
      <p v-else-if="!token" role="alert">邀请链接不完整，请从邮件中重新打开。</p>
      <form v-else @submit.prevent="submit">
        <fieldset :disabled="pending">
          <label>姓名<input v-model="form.name" autocomplete="name" maxlength="64" required /></label>
          <label>密码<input v-model="form.password" type="password" autocomplete="new-password" minlength="8" required /></label>
          <label>确认密码<input v-model="form.confirm" type="password" autocomplete="new-password" minlength="8" required /></label>
        </fieldset>
        <p v-if="error" class="error" role="alert">{{ error }}</p>
        <LoadingButton class="button primary wide" type="submit" :pending="pending" pending-label="激活中…">激活账号</LoadingButton>
      </form>
    </section>
  </AuthShell>
</template>
