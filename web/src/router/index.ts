import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'
import { ElMessage } from 'element-plus'
import axios from 'axios'
import { useAuthStore } from '@/stores/auth'

const routes: RouteRecordRaw[] = [
  { path: '/login', component: () => import('@/views/Login.vue'), meta: { public: true } },
  {
    path: '/',
    component: () => import('@/layouts/MainLayout.vue'),
    children: [
      { path: '', redirect: '/experiments' },
      { path: 'experiments', component: () => import('@/views/ExperimentList.vue') },
      { path: 'experiments/:id', component: () => import('@/views/ExperimentDetail.vue') },
      { path: 'my-group', component: () => import('@/views/MyGroup.vue') },
      {
        path: 'my-env',
        component: () => import('@/views/MyEnv.vue'),
        meta: { roles: ['STUDENT'] },
      },
      {
        path: 'submissions',
        component: () => import('@/views/SubmissionList.vue'),
        meta: { roles: ['STUDENT'] },
      },
      {
        path: 'admin/groups',
        component: () => import('@/views/admin/GroupManage.vue'),
        meta: { roles: ['TA', 'ADMIN'] },
      },
      {
        path: 'admin/users',
        component: () => import('@/views/admin/UserManage.vue'),
        meta: { roles: ['ADMIN'] },
      },
      {
        path: 'admin/hosts',
        component: () => import('@/views/admin/HostManage.vue'),
        meta: { roles: ['ADMIN'] },
      },
      {
        path: 'admin/experiments',
        component: () => import('@/views/admin/ExperimentManage.vue'),
        meta: { roles: ['ADMIN'] },
      },
      {
        path: 'admin/experiments/:id/submissions',
        component: () => import('@/views/admin/SubmissionProgress.vue'),
        meta: { roles: ['TA', 'ADMIN'] },
      },
      {
        path: 'admin/submissions/:id/review',
        component: () => import('@/views/admin/SubmissionReview.vue'),
        meta: { roles: ['TA', 'ADMIN'], fullWidth: true },
      },
      {
        path: 'admin/test-units',
        component: () => import('@/views/admin/TestUnitManage.vue'),
        meta: { roles: ['ADMIN'] },
      },
    ],
  },
  { path: '/:pathMatch(.*)*', redirect: '/experiments' },
]

const router = createRouter({ history: createWebHistory(), routes })

router.beforeEach(async (to) => {
  const auth = useAuthStore()
  if (to.meta.public) {
    if (auth.isLoggedIn && to.path === '/login') return '/experiments'
    return true
  }
  if (!auth.isLoggedIn) {
    return { path: '/login', query: { redirect: to.fullPath } }
  }
  if (!auth.user) {
    try {
      await auth.fetchMe()
    } catch (error) {
      if (axios.isAxiosError(error) && error.response?.status === 401) {
        await auth.logout()
        return { path: '/login', query: { redirect: to.fullPath } }
      }
      ElMessage.error('加载用户信息失败，请稍后重试')
      return false
    }
  }
  const roles = to.meta.roles as string[] | undefined
  if (roles && auth.user && !roles.includes(auth.user.role)) {
    ElMessage.warning('无权访问该页面')
    return '/experiments'
  }
  return true
})

export default router
