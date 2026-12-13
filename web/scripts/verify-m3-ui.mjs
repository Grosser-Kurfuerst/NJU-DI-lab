// M3 前端可执行验证脚本：直接导入生产校验/预检模块并断言组件接线。
// 运行：node --experimental-strip-types scripts/verify-m3-ui.mjs（Node 22+ 默认即可）
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

import {
  checkCodeFile,
  checkOfflineFile,
  checkOfflineReplacement,
  checkReportFile,
  checkWatermarkFile,
  matchesExtension,
  sumSelectedBytes,
} from '../src/utils/submissionUpload.ts'
import {
  buildPingRequest,
  isStaleResponse,
  pingView,
  sameCredentials,
} from '../src/utils/clickHousePing.ts'

const here = dirname(fileURLToPath(import.meta.url))
const src = join(here, '..', 'src')

let failures = 0
function check(name, condition, detail) {
  if (condition) {
    console.log(`  ok  ${name}`)
    return
  }
  failures += 1
  console.error(`FAIL  ${name}${detail ? ` -> ${detail}` : ''}`)
}

function file(name, mb) {
  return { name, size: Math.round(mb * 1024 * 1024) }
}

const spec = {
  eval_mode: 'BOTH',
  requires_watermark: true,
  report_max_mb: 50,
  code_max_mb: 100,
  watermark_max_mb: 2,
  offline_csv_total_max_mb: 20,
  offline_slots: [
    {
      slot_key: 'tables_summary',
      filename: 'tables_summary.csv',
      required: true,
      max_rows: 500,
      columns: [{ name: 'table_name', type: 'TEXT', required: true }],
    },
  ],
}

console.log('文件校验（依据 submission_spec 上限）')
check('50MB 报告通过', checkReportFile(spec, file('报告.pdf', 50)).ok)
check('51MB 报告被拒绝', !checkReportFile(spec, file('报告.pdf', 51)).ok)
check(
  '51MB 报告提示含上限',
  checkReportFile(spec, file('报告.pdf', 51)).message?.includes('50MB') === true,
)
check('.dat 报告被拒绝', !checkReportFile(spec, file('报告.dat', 1)).ok)
check('大写 .PDF 报告通过（忽略大小写）', checkReportFile(spec, file('报告.PDF', 1)).ok)
check('.zip 源码通过', checkCodeFile(spec, file('code.zip', 10)).ok)
check('.tar.gz 源码通过', checkCodeFile(spec, file('code.tar.gz', 10)).ok)
check('.tgz 源码通过', checkCodeFile(spec, file('code.TGZ', 10)).ok)
check('.rar 源码被拒绝', !checkCodeFile(spec, file('code.rar', 1)).ok)
check('101MB 源码被拒绝', !checkCodeFile(spec, file('code.zip', 101)).ok)
check('.txt 水印通过', checkWatermarkFile(spec, file('wm.txt', 1)).ok)
check('.dat 水印被拒绝', !checkWatermarkFile(spec, file('wm.dat', 1)).ok)
check('3MB 水印被拒绝', !checkWatermarkFile(spec, file('wm.txt', 3)).ok)
check('.csv 离线槽位通过', checkOfflineFile(spec, file('tables_summary.csv', 1), 0).ok)
check('.dat 离线槽位被拒绝', !checkOfflineFile(spec, file('t.csv.dat', 1), 0).ok)
check('离线合计超 20MB 被拒绝', !checkOfflineFile(spec, file('t2.csv', 19), 2 * 1024 * 1024).ok)
check('离线合计仍然合规时通过', checkOfflineFile(spec, file('t2.csv', 1), 2 * 1024 * 1024).ok)
check('扩展名匹配忽略大小写', matchesExtension('A.CSV', ['.csv']))

console.log('离线槽位替换（不得重复扣减旧文件）')
const selectedA = { name: 'tables_summary.csv', size: 8 * 1024 * 1024 }
const selectedB = { name: 'orders.csv', size: 12 * 1024 * 1024 }
const selection = { tables_summary: selectedA, orders: selectedB }
check('两个文件合计 20MB', sumSelectedBytes(selection) === 20 * 1024 * 1024)
check(
  'A→15MB 后合计 27MB 应被拒绝',
  !checkOfflineReplacement(spec, selection, 'tables_summary', file('tables_summary.csv', 15)).ok,
)
check(
  'A→15MB 拒绝提示含 20MB 上限',
  checkOfflineReplacement(spec, selection, 'tables_summary', file('tables_summary.csv', 15)).message?.includes(
    '20MB',
  ) === true,
)
check(
  'A→8MB 保持 20MB 应允许',
  checkOfflineReplacement(spec, selection, 'tables_summary', file('tables_summary.csv', 8)).ok,
)
check(
  'B→13MB 后合计 21MB 应被拒绝',
  !checkOfflineReplacement(spec, selection, 'orders', file('orders.csv', 13)).ok,
)
check(
  '槽位为空时按其余文件合计判断',
  checkOfflineReplacement(spec, { orders: selectedB }, 'tables_summary', file('tables_summary.csv', 8)).ok,
)
check(
  '单槽位替换成 20MB 仍在上限内',
  checkOfflineReplacement(spec, { tables_summary: selectedA }, 'tables_summary', file('tables_summary.csv', 20)).ok,
)

console.log('预检请求与共享凭据')
const typed = { database: 'classdb', username: 'reader', password: 'p@ss' }
const submitRequest = buildPingRequest(42, typed)
check('提交入口请求带 experiment_id', submitRequest.experiment_id === 42)
check('提交入口使用学生填写的数据库', submitRequest.database === 'classdb')
check('提交入口使用学生填写的用户名', submitRequest.username === 'reader')
check('提交入口使用学生填写的密码', submitRequest.password === 'p@ss')
const envRequest = buildPingRequest(undefined, typed)
check('MyEnv 入口不带 experiment_id', !('experiment_id' in envRequest))
check(
  'MyEnv 入口同样使用填写的凭据',
  envRequest.database === 'classdb' && envRequest.username === 'reader' && envRequest.password === 'p@ss',
)
check('提交请求与预检请求凭据完全一致', JSON.stringify(submitRequest.database) === JSON.stringify(envRequest.database))
check('sameCredentials 相同凭据为 true', sameCredentials(typed, { ...typed }))
check('sameCredentials 密码不同为 false', !sameCredentials(typed, { ...typed, password: 'other' }))
check('等待期间改密码后旧响应被判定过期', isStaleResponse(typed, { ...typed, password: 'changed' }))
check('凭据未变时响应生效', !isStaleResponse(typed, { ...typed }))

console.log('预检结果展示')
const okView = pingView({
  ok: true,
  stage: 'TABLES',
  matched_count: 2,
  total_expected: 2,
})
check('全部匹配为成功态', okView.state === 'ok' && okView.title === '预检通过')
const warnView = pingView({
  ok: true,
  stage: 'TABLES',
  matched_count: 1,
  total_expected: 2,
  missing_tables: ['dm_v_tr_etc_mx'],
})
check('缺表为警告态', warnView.state === 'warn')
check('缺表提示包含数量', warnView.missingText.includes('缺少 1 张'))
check('缺表提示包含表名', warnView.missingText.includes('dm_v_tr_etc_mx'))
const badView = pingView({ ok: false, stage: 'AUTH', matched_count: 0, total_expected: 0, message: 'x' })
check('失败为错误态', badView.state === 'bad' && badView.title === '预检失败')

console.log('组件接线静态断言')
const submitDialog = readFileSync(join(src, 'components', 'SubmitDialog.vue'), 'utf8')
const chPingButton = readFileSync(join(src, 'components', 'ChPingButton.vue'), 'utf8')
const myEnv = readFileSync(join(src, 'views', 'MyEnv.vue'), 'utf8')

check('SubmitDialog 只挂载一份预检组件', (submitDialog.match(/<ChPingButton/g) ?? []).length === 1)
check('SubmitDialog 与预检共享同一凭据对象', submitDialog.includes(':credentials="chCredentials"'))
check('SubmitDialog 不再自定义第二套凭据输入', !submitDialog.includes('placeholder="数据库名"'))
check('SubmitDialog 使用 spec 驱动校验', submitDialog.includes('checkReportFile(spec.value'))
check('SubmitDialog 离线槽位使用共享替换校验', submitDialog.includes('checkOfflineReplacement(spec.value'))
check('ChPingButton 通过 model-value 回写共享凭据', chPingButton.includes(':model-value="current.database"'))
check('ChPingButton 优先使用父组件凭据', chPingButton.includes('props.credentials ?? localCredentials'))
check('ChPingButton 丢弃过期响应', chPingButton.includes('isStaleResponse(snapshot, current.value)'))
check(
  '凭据变更后旧预检结论失效',
  /function updateCredential[\s\S]{0,400}?result\.value = null/.test(chPingButton),
)
check('ChPingButton 使用共享展示模型', chPingButton.includes('pingView(result.value)'))
check(
  '父组件重置共享凭据时清除旧预检结果',
  /watch\([\s\S]{0,400}?sameCredentials\(next, prev\)[\s\S]{0,120}?result\.value = null/.test(chPingButton),
)
check('SubmitDialog 重开弹窗时重置凭据', submitDialog.includes("chCredentials.password = ''"))
check('MyEnv 入口不传 experiment_id', /<ChPingButton\s*\/>/.test(myEnv))
check('密码不写入 localStorage', !/localStorage[^\n]*password/i.test(submitDialog + chPingButton))
check('密码不打印到日志', !/console\.(log|info|debug)[^\n]*password/i.test(submitDialog + chPingButton))

if (failures > 0) {
  console.error(`\n${failures} 项校验失败`)
  process.exit(1)
}
console.log('\n全部前端校验通过')
