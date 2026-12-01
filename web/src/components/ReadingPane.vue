<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Archive, ArrowDown, ArrowLeft, BellRing, Code, Download, FileArchive, Flag, Forward, ImageOff, MailOpen, Paperclip, Pencil,
  Printer, Reply, ReplyAll, ShieldAlert, Trash2,
} from 'lucide-vue-next'
import { api, ApiError, type Address } from '../api'
import { escapeHTML, fullAddr, fullDate, replySubject, size, who, whoList } from '../format'
import { t } from '../i18n'
import Avatar from './Avatar.vue'
import InviteCard from './InviteCard.vue'
import {
  archiveSelected, currentFolder, deleteSelected, findSummary, moveSelected, openCompose, openDraft, openMessage, reportError, roleFolder,
  setFlag, state, toast,
} from '../store'

defineEmits<{ back: [] }>()

const frame = ref<HTMLIFrameElement>()
const msg = computed(() => state.current?.message)
const summary = computed(() => findSummary(state.currentUID))
const isDraft = computed(() => currentFolder()?.role === 'drafts')
const files = computed(() => (msg.value?.attachments ?? []).filter((a) => !a.inline || !a.content_id))

const srcdoc = computed(() => {
  if (!state.current) return ''
  // Письмо — в iframe sandbox без allow-scripts. <base target=_blank> открывает ссылки во вкладке.
  // min-width писем (таблицы на 600px) не должен раздвигать страницу шире экрана.
  return `<!doctype html><html><head><meta charset="utf-8"><base target="_blank">
<style>
  html,body{margin:0;background:#fff;color:#1d2330}
  body{font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Arial,sans-serif;padding:14px 16px 18px;overflow-wrap:anywhere;word-break:break-word}
  img,svg,video,canvas{max-width:100%!important;height:auto!important}
  table{max-width:100%!important;height:auto!important}
  td,th,div,p,center,blockquote,h1,h2,h3,span,a{max-width:100%!important}
  td,th,h1,h2,h3{white-space:normal!important}
  body *{min-width:0!important;box-sizing:border-box}
  blockquote{margin:8px 0;padding-left:12px;border-left:3px solid #c9d2e3;color:#4b5565}
  pre{white-space:pre-wrap}
</style></head><body>${state.current.body_html}</body></html>`
})

// Ширина вёрстки письма до масштабирования. Сбрасывается при смене письма и повороте экрана.
let natural = 0
function fit(remeasure = false) {
  const f = frame.value
  const doc = f?.contentDocument
  const root = doc?.documentElement
  if (!f || !root || !doc.body) return
  const avail = f.clientWidth
  if (avail < 2) return
  if (remeasure || !natural) {
    const prev = root.style.zoom
    root.style.zoom = ''
    natural = Math.max(doc.body.scrollWidth, root.scrollWidth)
    root.style.zoom = prev
  }
  // Письмо с жёсткой шириной уже рамки уменьшаем целиком: колонки остаются, страница не растёт.
  const scale = natural > avail + 1 ? Math.round((avail / natural) * 1000) / 1000 : 1
  const zoom = scale < 1 ? String(scale) : ''
  if (root.style.zoom !== zoom) root.style.zoom = zoom
  const h = `${Math.ceil(root.getBoundingClientRect().height)}px`
  if (f.style.height !== h) f.style.height = h
}
function onLoad() {
  natural = 0
  fit(true)
  const doc = frame.value?.contentDocument
  if (!doc) return
  new ResizeObserver(() => fit(false)).observe(doc.documentElement)
  doc.querySelectorAll('img').forEach((img) => img.addEventListener('load', () => fit(true)))
}
function onResize() { fit(true) }
onMounted(() => window.addEventListener('resize', onResize))
onBeforeUnmount(() => window.removeEventListener('resize', onResize))
watch(srcdoc, () => { natural = 0; nextTick(() => fit(true)) })

const me = () => state.me?.mailbox.toLowerCase() ?? ''
const notMe = (list: Address[] = []) => list.filter((a) => a.email.toLowerCase() !== me())

function quoteHTML(): string {
  const m = msg.value!
  const head = `${escapeHTML(fullDate(m.date))}, ${escapeHTML(fullAddr(m.from[0] ?? { email: '' }))} ${t('compose.wrote')}:`
  return `<p>${head}</p><blockquote type="cite">${state.current!.body_html}</blockquote>`
}

function reply(all: boolean) {
  const m = msg.value
  if (!m) return
  const primary = m.reply_to?.length ? m.reply_to : m.from
  const to = all ? notMe([...primary, ...m.to]) : primary
  openCompose({
    to: to.length ? to : primary,
    cc: all ? notMe(m.cc) : [],
    subject: replySubject(m.subject, 'Re'),
    quote: quoteHTML(),
    inReplyTo: m.message_id,
    references: m.references,
    source: { folder: m.folder, uid: m.uid, mode: 'reply' },
  })
}

function forward() {
  const m = msg.value
  if (!m) return
  const head = [
    `-------- ${t('compose.forwarded')} --------`,
    `From: ${escapeHTML(whoList(m.from))}`,
    `Date: ${escapeHTML(fullDate(m.date))}`,
    `Subject: ${escapeHTML(m.subject)}`,
    `To: ${escapeHTML(whoList(m.to))}`,
  ].join('<br>')
  openCompose({
    subject: replySubject(m.subject, 'Fwd'),
    quote: `<p>${head}</p>${state.current!.body_html}`,
    source: { folder: m.folder, uid: m.uid, mode: 'forward' },
  })
}

const archive = () => void archiveSelected()

// --- уведомление о прочтении --------------------------------------------------------
// Спрашиваем, если отправитель просил уведомление, оно ещё не отправлено и письмо
// не своё (не «Отправленные» и не «Черновики»). Настройка «всегда» отправляет сама,
// но только если адрес совпадает с отправителем — иначе тоже спрашиваем.
const mdnDone = ref(new Set<string>())
const mdnKey = computed(() => (msg.value ? `${msg.value.folder}\u0000${msg.value.uid}` : ''))
const mdnAsk = computed(() => {
  const m = msg.value
  if (!m?.mdn_to || m.flags.includes('$MDNSent') || mdnDone.value.has(mdnKey.value)) return false
  const role = currentFolder()?.role
  return role !== 'sent' && role !== 'drafts' && state.prefs.mdn_mode !== 'never'
})
async function mdn(send: boolean, auto = false) {
  const m = msg.value
  if (!m) return
  const key = mdnKey.value
  try {
    await api.mdn(m.folder, m.uid, send, auto)
    mdnDone.value = new Set(mdnDone.value).add(key)
    if (send) toast(auto ? t('mdn.sentAuto', { to: m.mdn_to ?? '' }) : t('mdn.sent'))
  } catch (e) {
    if (e instanceof ApiError && e.code === 'mdn.confirm') return // остаётся вопрос
    if (e instanceof ApiError && e.code === 'mdn.not_requested') { mdnDone.value = new Set(mdnDone.value).add(key); return }
    reportError(e)
  }
}
watch(mdnKey, () => { if (mdnAsk.value && state.prefs.mdn_mode === 'always') void mdn(true, true) })

// --- печать ----------------------------------------------------------------------
// Отдельный невидимый iframe с заголовками и телом письма; печатается только он.
function printMessage() {
  const m = msg.value
  if (!m || !state.current) return
  const row = (k: string, v: string) => (v ? `<tr><th>${escapeHTML(k)}</th><td>${escapeHTML(v)}</td></tr>` : '')
  const doc = `<!doctype html><html><head><meta charset="utf-8"><title>${escapeHTML(m.subject)}</title>
<style>
  body{font:12pt/1.45 -apple-system,"Segoe UI",Roboto,Arial,sans-serif;color:#000;margin:0}
  h1{font-size:15pt;margin:0 0 8pt} table.h{border-collapse:collapse;margin-bottom:10pt;font-size:10pt}
  table.h th{text-align:left;padding:1pt 10pt 1pt 0;color:#555;font-weight:normal;vertical-align:top}
  hr{border:0;border-top:1px solid #999;margin:0 0 12pt} img{max-width:100%;height:auto}
  blockquote{margin:6pt 0;padding-left:10pt;border-left:2px solid #999}
  @page{margin:16mm}
</style></head><body>
<h1>${escapeHTML(m.subject || t('list.nosubject'))}</h1>
<table class="h">${row(t('compose.from'), whoList(m.from))}${row(t('read.to'), whoList(m.to))}${row(t('read.cc'), whoList(m.cc ?? []))}${row(t('read.date'), fullDate(m.date))}${row(t('read.attachments'), files.value.map((a) => a.filename).join(', '))}</table>
<hr>${state.current.body_html}</body></html>`
  const f = document.createElement('iframe')
  f.setAttribute('sandbox', 'allow-same-origin allow-modals')
  f.style.cssText = 'position:fixed;right:0;bottom:0;width:0;height:0;border:0'
  f.srcdoc = doc
  f.onload = () => {
    const done = () => setTimeout(() => f.remove(), 500)
    f.contentWindow?.addEventListener('afterprint', done)
    f.contentWindow?.focus()
    f.contentWindow?.print()
    setTimeout(done, 60_000)
  }
  document.body.appendChild(f)
}
const junk = () => { const j = roleFolder('junk'); if (j) void moveSelected(j.name) }

defineExpose({ reply, forward })
</script>

<template>
  <section class="reading" aria-live="polite">
    <div v-if="!msg" class="empty">
      <MailOpen :size="44" />
      <p>{{ state.loadingMessage ? '…' : t('read.empty') }}</p>
      <p class="faint hint">{{ t('help.shortcuts') }}</p>
    </div>
    <template v-else>
      <div class="toolbar">
        <button class="icon-btn back" aria-label="back" @click="$emit('back')"><ArrowLeft :size="18" /></button>
        <button v-if="isDraft" class="btn primary" :aria-label="t('read.continue')" :title="t('read.continue')" @click="openDraft(msg.uid)"><Pencil :size="15" /> <span class="lbl">{{ t('read.continue') }}</span></button>
        <template v-else>
        <button class="btn" :aria-label="t('read.reply')" :title="t('read.reply')" @click="reply(false)"><Reply :size="15" /> <span class="lbl">{{ t('read.reply') }}</span></button>
        <button class="btn" :aria-label="t('read.replyAll')" :title="t('read.replyAll')" @click="reply(true)"><ReplyAll :size="15" /> <span class="lbl">{{ t('read.replyAll') }}</span></button>
        <button class="btn" :aria-label="t('read.forward')" :title="t('read.forward')" @click="forward"><Forward :size="15" /> <span class="lbl">{{ t('read.forward') }}</span></button>
        </template>
        <span class="spacer" />
        <button v-if="roleFolder('archive')" class="icon-btn" :title="t('read.archive')" @click="archive"><Archive :size="17" /></button>
        <button v-if="roleFolder('junk')" class="icon-btn" :title="t('read.junk')" @click="junk"><ShieldAlert :size="17" /></button>
        <button class="icon-btn" :title="t('read.delete')" :aria-label="t('read.delete')" @click="deleteSelected"><Trash2 :size="17" /></button>
        <button class="icon-btn" :class="{ active: summary?.flagged }" :title="t('read.flag')" :aria-label="t('read.flag')"
                @click="setFlag([msg.uid], '\\Flagged', !summary?.flagged)"><Flag :size="17" /></button>
        <button class="icon-btn" :title="t('read.unread')" :aria-label="t('read.unread')" @click="setFlag([msg.uid], '\\Seen', false)"><MailOpen :size="17" /></button>
        <button class="icon-btn" :title="t('read.print')" :aria-label="t('read.print')" data-test="print" @click="printMessage"><Printer :size="17" /></button>
        <a class="icon-btn" :title="t('read.source')" :aria-label="t('read.source')" :href="api.rawURL(msg.folder, msg.uid)"><Code :size="17" /></a>
      </div>

      <div class="scroll content">
        <h1 class="subject">
          <span v-if="msg.priority === 1" class="prio high" :title="t('msg.highPriority')">!</span>
          <ArrowDown v-else-if="msg.priority === 5" :size="16" class="prio low" :aria-label="t('msg.lowPriority')" />
          {{ msg.subject || t('list.nosubject') }}
        </h1>
        <div class="from">
          <Avatar :addr="msg.from[0]" :size="40" />
          <div class="who">
            <div><strong>{{ who(msg.from[0]) }}</strong> <span class="faint">&lt;{{ msg.from[0]?.email }}&gt;</span></div>
            <div class="muted ellipsis">{{ t('read.to') }}: {{ whoList(msg.to) }}</div>
            <div v-if="msg.cc?.length" class="muted ellipsis">{{ t('read.cc') }}: {{ whoList(msg.cc) }}</div>
          </div>
          <span class="faint date">{{ fullDate(msg.date) }}</span>
        </div>

        <div v-if="mdnAsk" class="banner" data-test="mdn-banner">
          <BellRing :size="16" /> <span class="banner-text">{{ t('mdn.ask', { to: msg.mdn_to ?? '' }) }}</span>
          <button class="btn" @click="mdn(true)">{{ t('mdn.send') }}</button>
          <button class="btn" @click="mdn(false)">{{ t('mdn.dontSend') }}</button>
        </div>

        <InviteCard v-if="msg.invite" :msg="msg" :inv="msg.invite" :view="state.current!.invite" />

        <div v-if="state.current!.blocked_images" class="banner">
          <ImageOff :size="16" /> <span class="banner-text">{{ t('read.images') }}</span>
          <button class="btn" @click="openMessage(msg.uid, true)">{{ t('read.showImages') }}</button>
        </div>

        <div v-if="files.length" class="files">
          <a v-for="a in files" :key="a.index" class="file" :href="api.partURL(msg.folder, msg.uid, a.index, true)">
            <Paperclip :size="15" />
            <span class="ellipsis">{{ a.filename }}</span>
            <span class="faint">{{ size(a.size) }}</span>
            <Download :size="14" class="faint" />
          </a>
          <a v-if="files.length > 1" class="file zip" data-test="zip-all"
             :href="api.zipURL(msg.folder, msg.uid, msg.subject || 'attachments')">
            <FileArchive :size="15" />
            <span>{{ t('read.zipAll') }}</span>
            <Download :size="14" class="faint" />
          </a>
        </div>

        <iframe ref="frame" class="body" title="message" :srcdoc="srcdoc"
                sandbox="allow-same-origin allow-popups allow-popups-to-escape-sandbox" @load="onLoad" />
      </div>
    </template>
  </section>
</template>

<style scoped>
.reading { display: flex; flex-direction: column; min-width: 0; max-width: 100%; background: var(--pane); container-type: inline-size; overflow-x: clip; }
.empty { margin: auto; text-align: center; color: var(--text-3); padding: 24px; }
.hint { max-width: 320px; font-size: 12px; }
.toolbar {
  display: flex; align-items: center; gap: 6px; min-width: 0; padding: 8px 12px;
  border-bottom: 1px solid var(--border); overflow-x: auto; scrollbar-width: none;
}
.toolbar::-webkit-scrollbar { display: none; }
.toolbar .btn, .toolbar .icon-btn, .toolbar a.icon-btn { flex: none; }
@container (max-width: 620px) { .toolbar .lbl { display: none; } .toolbar .btn { padding: 0 8px; } }
.spacer { flex: 1; }
.back { display: none; }
.content { flex: 1; min-width: 0; padding: 16px 22px 24px; overflow-x: hidden; }
.subject { margin: 0 0 14px; font-size: 19px; line-height: 1.3; overflow-wrap: anywhere; }
.from { display: flex; gap: 12px; align-items: flex-start; min-width: 0; }
.who { flex: 1; min-width: 0; display: grid; gap: 2px; overflow-wrap: anywhere; }
.date { flex: none; font-size: 12px; white-space: nowrap; }
.banner {
  margin: 14px 0 0; display: flex; align-items: center; flex-wrap: wrap; gap: 10px; min-width: 0; padding: 8px 12px;
  border-radius: 8px; background: var(--pane-alt); border: 1px solid var(--border); color: var(--text-2);
}
.banner-text { flex: 1; min-width: 0; }
.banner .btn { margin-left: auto; height: 26px; }
.banner .btn + .btn { margin-left: 0; }
.prio { display: inline-flex; vertical-align: 1px; margin-right: 4px; }
.prio.high { color: #fff; background: var(--danger); border-radius: 4px; width: 18px; height: 18px; justify-content: center;
  align-items: center; font-size: 13px; font-weight: 800; }
.prio.low { color: var(--text-3); }
.files { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 14px; }
.file {
  display: inline-flex; align-items: center; gap: 8px; max-width: 280px; padding: 6px 10px;
  border: 1px solid var(--border); border-radius: 8px; color: var(--text); text-decoration: none; background: var(--pane-alt);
}
.file:hover { border-color: var(--accent); }
.file.zip { color: var(--accent); border-style: dashed; }
.body { display: block; width: 100%; max-width: 100%; min-width: 0; min-height: 80px; border: 0; margin-top: 16px; border-radius: 8px; background: #fff; }
:root:not([data-theme='dark']) .body { margin-left: -16px; width: calc(100% + 32px); max-width: calc(100% + 32px); }
@media (max-width: 760px) {
  .back { display: inline-flex; }
  .toolbar { gap: 2px; padding: 8px; }
  .toolbar .lbl { display: none; }
  .toolbar .btn { height: 28px; padding: 0 6px; }
  .toolbar .icon-btn { width: 28px; height: 28px; }
}
</style>
