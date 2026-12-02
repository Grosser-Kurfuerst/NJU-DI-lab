import { createApp } from 'vue'
import { createPinia } from 'pinia'
import ElementPlus, { ElMessage } from 'element-plus'
import 'element-plus/dist/index.css'
import './styles/theme.css'
import App from './App.vue'
import router from './router'
import { setForbiddenHandler, setUnauthorizedHandler } from './api/http'
import { useAuthStore } from './stores/auth'
import { useGroupStore } from './stores/group'

const app = createApp(App)
const pinia = createPinia()
app.use(pinia)
app.use(router)
app.use(ElementPlus)

setUnauthorizedHandler(() => {
  const auth = useAuthStore(pinia)
  auth.resetSession()
  useGroupStore(pinia).reset()
  if (router.currentRoute.value.path !== '/login') {
    router.replace({ path: '/login', query: { redirect: router.currentRoute.value.fullPath } }).catch(() => {})
  }
})

setForbiddenHandler((message) => {
  ElMessage.warning(message)
})

app.mount('#app')
