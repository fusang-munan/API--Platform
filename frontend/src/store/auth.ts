import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import { authAPI } from '../api/auth'
import { bindSessionRefresh, token } from '../api/client'
import type { LoginChallenge, Role, Session, User } from '../api/types'

export const useAuthStore = defineStore('auth', () => {
  const user = ref<User | null>(null)
  const identity = ref<Role | null>(null)
  const identities = ref<Role[]>([])
  const ready = ref(false)
  const loading = ref(false)
  const isAuthenticated = computed(() => Boolean(user.value && token.get()))
  let bootstrapFlight: Promise<void> | null = null

  function clearSession() {
    token.set(null)
    user.value = null
    identity.value = null
    identities.value = []
  }

  function applySession(session: Session) {
    user.value = session.user
    identity.value = session.identity
    if (session.identities) identities.value = session.identities
    else if (!identities.value.includes(session.identity)) identities.value = [session.identity]
  }

  async function establishSession(session: Session) {
    applySession(session)
    token.set(session.access_token)
    ready.value = true
    if (!session.identities) {
      // Older servers returned the full list only from /me.
      try { await loadMe() } catch { /* the session response still establishes the selected identity */ }
    }
  }

  bindSessionRefresh({
    update(session) {
      if (session.user.id !== user.value?.id || session.identity !== identity.value) {
        clearSession()
        // Reload the workspace with the browser's current session. Retire old
        // components before any of their requests can use the new identity.
        window.location.replace('/')
        return false
      }
      applySession(session)
      return true
    },
    expired: clearSession,
  })

  async function bootstrap() {
    if (ready.value) return
    if (!bootstrapFlight) {
      bootstrapFlight = (async () => {
        try {
          const session = await authAPI.refresh()
          if (!ready.value) await establishSession(session)
        } catch {
          if (!ready.value) clearSession()
        } finally {
          ready.value = true
        }
      })().finally(() => { bootstrapFlight = null })
    }
    await bootstrapFlight
  }

  async function login(email: string, password: string): Promise<LoginChallenge | null> {
    loading.value = true
    try {
      const challenge = await authAPI.login({ email, password })
      identities.value = challenge.identities
      if (challenge.identities.length === 1) {
        await completeSession(challenge.identities[0])
        return null
      }
      return challenge
    } finally {
      loading.value = false
    }
  }

  async function completeSession(selected: Role) {
    loading.value = true
    try {
      await establishSession(await authAPI.createSession(selected))
    } finally {
      loading.value = false
    }
  }

  async function logout() {
    await authAPI.logout()
    clearSession()
  }

  async function loadMe() {
    const me = await authAPI.me()
    user.value = me.user
    identity.value = me.identity
    identities.value = me.identities
  }

  function hasRole(role?: Role | Role[]) {
    const active = identity.value ?? user.value?.role
    if (!role || !active) return true
    const required = Array.isArray(role) ? role : [role]
    if (!required.includes(active)) return false
    if (identities.value.length > 0 && !identities.value.includes(active)) return false
    return true
  }

  function canAccess(role: Role) {
    if (!hasRole(role)) return false
    return identities.value.length === 0 || identities.value.includes(role)
  }

  return {
    user, identity, identities, ready, loading, isAuthenticated,
    bootstrap, login, completeSession, logout, loadMe, hasRole, canAccess,
  }
})
