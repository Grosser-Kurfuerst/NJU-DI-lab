import { ref } from 'vue'
import { defineStore } from 'pinia'
import * as groupApi from '@/api/group'
import type { MyGroup, PublicGroup } from '@/api/types'

export const useGroupStore = defineStore('group', () => {
  const mine = ref<MyGroup | null>(null)
  const openGroups = ref<PublicGroup[]>([])
  const loading = ref(false)

  async function loadMine() {
    mine.value = await groupApi.myGroup()
  }

  async function loadOpen() {
    openGroups.value = await groupApi.listGroups(true)
  }

  async function refresh() {
    loading.value = true
    try {
      await Promise.all([loadMine(), loadOpen()])
    } finally {
      loading.value = false
    }
  }

  function reset() {
    mine.value = null
    openGroups.value = []
  }

  return { mine, openGroups, loading, loadMine, loadOpen, refresh, reset }
})
