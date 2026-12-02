<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import UserProfileDrawer from '@/components/UserProfileDrawer.vue'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const drawerVisible = ref(false)

const activeMenu = computed(() => {
  if (route.path.startsWith('/admin/groups')) return '/admin/groups'
  if (route.path.startsWith('/admin/users')) return '/admin/users'
  if (route.path.startsWith('/admin/experiments')) return '/admin/experiments'
  if (route.path.startsWith('/my-group')) return '/my-group'
  return '/experiments'
})

async function handleLogout() {
  await auth.logout()
  router.push('/login')
}
</script>

<template>
  <el-container class="layout">
    <el-header class="header">
      <div class="brand" @click="router.push('/experiments')">数据集成实验平台</div>
      <el-menu :default-active="activeMenu" mode="horizontal" class="menu" router :ellipsis="false">
        <el-menu-item index="/experiments">实验</el-menu-item>
        <el-menu-item index="/my-group">我的小组</el-menu-item>
        <el-menu-item v-if="auth.isStaff" index="/admin/groups">小组管理</el-menu-item>
        <el-menu-item v-if="auth.isAdmin" index="/admin/users">用户管理</el-menu-item>
        <el-menu-item v-if="auth.isAdmin" index="/admin/experiments">实验管理</el-menu-item>
      </el-menu>
      <el-dropdown @command="(cmd: string) => (cmd === 'logout' ? handleLogout() : (drawerVisible = true))">
        <span class="user-entry">{{ auth.user?.username || auth.user?.real_name || '账号' }}</span>
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item command="profile">个人资料</el-dropdown-item>
            <el-dropdown-item command="logout" divided>退出登录</el-dropdown-item>
          </el-dropdown-menu>
        </template>
      </el-dropdown>
    </el-header>
    <el-main class="main">
      <router-view :key="route.fullPath" />
    </el-main>
    <UserProfileDrawer v-model="drawerVisible" />
  </el-container>
</template>

<style scoped>
.layout {
  min-height: 100vh;
  background: var(--el-bg-color-page);
}
.header {
  display: flex;
  align-items: center;
  gap: 24px;
  background: #fff;
  border-bottom: 1px solid var(--el-border-color-light);
}
.brand {
  font-weight: 700;
  font-size: 17px;
  cursor: pointer;
  white-space: nowrap;
}
.menu {
  flex: 1;
  border-bottom: none;
}
.user-entry {
  cursor: pointer;
  color: var(--el-color-primary);
}
.main {
  max-width: 1200px;
  width: 100%;
  margin: 0 auto;
}
</style>
