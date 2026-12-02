import { get, post } from './http'
import type { MyGroup, PublicGroup } from './types'

export function listGroups(onlyOpen: boolean) {
  return get<PublicGroup[]>('/groups', { only_open: onlyOpen ? 'true' : 'false' })
}

export function myGroup() {
  return get<MyGroup | null>('/groups/my')
}

export function createGroup(name: string) {
  return post<MyGroup>('/groups/create', { name })
}

export function joinGroup(body: { group_id?: number; group_no?: number }) {
  return post<MyGroup>('/groups/join', body)
}

export function leaveGroup() {
  return post<null>('/groups/leave')
}
