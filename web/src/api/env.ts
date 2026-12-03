import { get, post, put } from './http'
import type {
  AdminHostEnv,
  HostPayload,
  HostPingResult,
  HostView,
  MyEnvView,
  PortMapping,
  StaticEnvPayload,
} from './types'

export function myEnv() {
  return get<MyEnvView>('/env/my')
}

export function provisionEnv() {
  return post<MyEnvView>('/env/provision')
}

export function startEnv() {
  return post<null>('/env/start')
}

export function stopEnv() {
  return post<null>('/env/stop')
}

export function resetEnv(confirmGroupName: string) {
  return post<MyEnvView>('/env/reset', { confirm_group_name: confirmGroupName })
}

export function updateEnvPorts(portConfigVersion: number, mappings: PortMapping[]) {
  return put<MyEnvView>('/env/ports', { port_config_version: portConfigVersion, mappings })
}

export function listHosts() {
  return get<HostView[]>('/admin/hosts')
}

export function createHost(payload: HostPayload) {
  return post<HostView>('/admin/hosts', payload)
}

export function updateHost(id: number, payload: HostPayload) {
  return put<HostView>(`/admin/hosts/${id}`, payload)
}

export function pingHost(id: number) {
  return post<HostPingResult>(`/admin/hosts/${id}/ping`)
}

export function listHostEnvironments(id: number) {
  return get<AdminHostEnv[]>(`/admin/hosts/${id}/environments`)
}

export function setStaticEnv(groupId: number, payload: StaticEnvPayload) {
  return put<null>(`/admin/groups/${groupId}/static-env`, payload)
}

export function reconcileHost(id: number) {
  return post<HostView>(`/admin/hosts/${id}/reconcile-gateway`)
}
