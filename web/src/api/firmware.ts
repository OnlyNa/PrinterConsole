import { request } from './client'

export interface FirmwarePackage {
  id: string
  name: string
  size: number
  version: string
  build: string
  sha256: string
  models: string[]
  min_hw: number
}
export interface FirmwareRow {
  device_id: string
  job: string
  host: string
  name: string
  current: string
  hw: number
  model: string
  state: string
  message: string
  progress: number
  speed: number
  action: string
  logs: string[] | null
}
export const defaults = () => ({ concurrency: 0, allow_reinstall: true, allow_downgrade: true, auto_reboot: true })
export interface FirmwareTask extends ReturnType<typeof defaults> {
  id: string
  created: string
  package: FirmwarePackage
  rows: FirmwareRow[]
}
type Credential = { saved: boolean; pending: boolean }
function call<T>(path: string, method = 'GET', data?: unknown) {
  return request<T>('/api/v1/' + path, {
    method,
    headers: {
      'X-PrinterConsole-Firmware': '1',
      'Content-Type': data instanceof File ? 'application/octet-stream' : 'application/json',
    },
    body: data instanceof File ? data : JSON.stringify(data),
  })
}
const tasks = 'firmware/tasks'
export const firmware = {
  credential: (method = 'GET', password?: string) =>
    call<Credential>('settings/firmware-credential', method, password ? { password } : undefined),
  upload: (file: File) => call<FirmwarePackage>('firmware/packages?name=' + encodeURIComponent(file.name), 'POST', file),
  check: (package_id: string, devices: string[], options: ReturnType<typeof defaults>) =>
    call<FirmwareTask>('firmware/precheck', 'POST', { package_id, devices, ...options }),
  start: (preview_id: string) => call<FirmwareTask>(tasks, 'POST', { preview_id }),
  list: () => call<FirmwareTask[]>(tasks),
  get: (id: string) => call<FirmwareTask>(tasks + '/' + id),
  action: (id: string, action: 'cancel' | 'recheck', device = '') =>
    call(tasks + '/' + id + '/' + action + '?device_id=' + encodeURIComponent(device), 'POST'),
}
