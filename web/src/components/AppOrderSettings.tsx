import { useLayoutEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from 'react'
import { useLocation } from 'react-router'
import { GripVertical, Star } from 'lucide-react'
import type { AppOrderUpdate } from '../api'
import { useMeta } from '../data'
import { legacyPins, orderApps, t, useAppOrder } from '../prefs'
import { AppIcon } from './AppIcon'
import { Card, QueryState } from './ui'

// Keep the captured handle in its original DOM position until release. Moving it in
// the document mid-gesture can lose touch capture and dispatch a click to another row.
function dragApp(event: ReactPointerEvent<HTMLButtonElement>, from: number, begin: () => void, done: (to: number) => void) {
  const handle: HTMLButtonElement = event.currentTarget
  const { pointerId, clientY: startY } = event
  const list = handle.closest('ol')!
  const rows = Array.from(list.children) as HTMLLIElement[]
  const count = rows.length
  const row = rows[from]
  const height = rows[0].getBoundingClientRect().height
  const grab = startY - row.getBoundingClientRect().top
  // The touch target extends into the card inset, beyond the list's left edge.
  const inset = list.getBoundingClientRect().left - handle.getBoundingClientRect().left
  const controller = new AbortController()
  const options = { signal: controller.signal }
  let x = event.clientX, y = startY, target = from, frame = 0
  let lastTime = performance.now()
  handle.setPointerCapture(pointerId)

  function position() {
    const { top, left, right } = list.getBoundingClientRect()
    if (x < left - inset || x > right || y < top || y >= top + count * height || y < 0 || y >= window.innerHeight) return -1
    const slot = Math.max(0, Math.min(count - 1, (y - top - grab) / height))
    row.style.transform = `translateY(${(slot - from) * height}px)`
    return Math.round(slot)
  }

  function render(time: number) {
    const bounds = list.getBoundingClientRect()
    const bottom = bounds.top + count * height
    const edge = 56
    const speed = y < 2 * edge && bounds.top < edge ? -Math.min(1, (2 * edge - y) / edge)
      : y > window.innerHeight - edge && bottom > window.innerHeight ? (y - window.innerHeight + edge) / edge : 0
    if (speed && x >= bounds.left - inset && x <= bounds.right && y >= 0 && y < window.innerHeight) {
      window.scrollBy({ top: speed * Math.min(time - lastTime, 32) * 0.65, behavior: 'instant' })
    }
    lastTime = time
    const to = position()
    if (to !== target) {
      target = to
      if (to < 0) row.style.transform = ''
      row.style.opacity = to < 0 ? '0.5' : ''
      rows.forEach((item, i) => {
        if (i === from) return
        const shift = i > from && i <= to ? -height : to >= 0 && i >= to && i < from ? height : 0
        item.style.transform = shift ? `translateY(${shift}px)` : ''
      })
    }
    frame = requestAnimationFrame(render)
  }

  function finish(to: number) {
    controller.abort()
    cancelAnimationFrame(frame)
    if (handle.hasPointerCapture(pointerId)) handle.releasePointerCapture(pointerId)
    rows.forEach((item) => { item.style.transform = '' })
    row.style.opacity = ''
    done(to)
  }
  const cancel = () => finish(-1)
  handle.addEventListener('pointermove', (e) => {
    if (e.pointerId !== pointerId) return
    x = e.clientX
    y = e.clientY
    if (!frame && Math.abs(y - startY) > 4) {
      begin()
      frame = requestAnimationFrame(render)
    }
  }, options)
  handle.addEventListener('pointerup', (e) => {
    if (e.pointerId !== pointerId) return
    x = e.clientX
    y = e.clientY
    finish(frame ? position() : -1)
  }, options)
  for (const type of ['pointercancel', 'lostpointercapture'] as const) {
    handle.addEventListener(type, (e) => { if (e.pointerId === pointerId) cancel() }, options)
  }
  window.addEventListener('blur', cancel, options)
  window.addEventListener('keydown', (e) => { if (e.key === 'Escape') cancel() }, options)
  return cancel
}

function OrderHandle({ app, index, count, dragging, onDrag, onStep }: {
  app: { name: string; bundle: string }
  index: number
  count: number
  dragging: number | null
  onDrag: (event: ReactPointerEvent<HTMLButtonElement>, begin: () => void) => void
  onStep: (offset: number, handle: HTMLButtonElement) => void
}) {
  const handle = useRef<HTMLButtonElement>(null)
  const menu = useRef<HTMLDivElement>(null)
  const suppressClick = useRef(false)
  const [open, setOpen] = useState(false)
  const [above, setAbove] = useState(false)

  useLayoutEffect(() => {
    if (!open) return
    const align = () => {
      const rect = handle.current!.getBoundingClientRect()
      const below = window.innerHeight - rect.bottom
      setAbove(below < menu.current!.offsetHeight + 12 && rect.top > below)
    }
    align()
    window.addEventListener('resize', align)
    return () => window.removeEventListener('resize', align)
  }, [open, index, count])

  function step(offset: number) {
    if (index + offset < 0 || index + offset >= count) return
    setOpen(false)
    onStep(offset, handle.current!)
  }

  return (
    <div className="relative -mr-1 -ml-3 shrink-0 sm:-ml-2"
      onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget)) setOpen(false) }}
      onKeyDown={(e) => {
        if (e.key === 'Escape' && open) {
          setOpen(false)
          handle.current?.focus({ preventScroll: true })
        }
        if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
          e.preventDefault()
          step(e.key === 'ArrowUp' ? -1 : 1)
        }
      }}>
      <button
        ref={handle}
        type="button"
        data-drag-handle={app.bundle}
        aria-label={t(`调整 ${app.name} 的顺序`, `Reorder ${app.name}`)}
        aria-description={t(`第 ${index + 1} 位，共 ${count} 款`, `Position ${index + 1} of ${count}`)}
        aria-expanded={open}
        aria-keyshortcuts="ArrowUp ArrowDown"
        disabled={dragging !== null && dragging !== index}
        title={t('拖动排序，或点击微调', 'Drag to reorder or click to move one place')}
        onPointerDown={(event) => {
          suppressClick.current = false
          onDrag(event, () => {
            // Releasing a drag can still fire click, even back at the original position.
            suppressClick.current = true
            setOpen(false)
          })
        }}
        onContextMenu={(event) => event.preventDefault()}
        onClick={(e) => {
          if (dragging !== null || (e.detail > 0 && suppressClick.current)) return
          e.currentTarget.focus({ preventScroll: true })
          setOpen(!open)
        }}
        className={`flex size-11 touch-none scroll-mt-20 items-center justify-center rounded-full select-none sm:size-9 ${dragging === index
          ? 'cursor-grabbing bg-primary-soft text-primary'
          : 'cursor-grab text-text-3 hover:bg-fill hover:text-text-2 active:bg-primary-soft active:text-primary aria-expanded:bg-primary-soft aria-expanded:text-primary'}`}
      >
        <GripVertical size={18} aria-hidden />
      </button>
      {open && (
        <div ref={menu} className={`material-pop pop-in absolute left-0 z-30 w-max min-w-32 rounded-[14px] p-1.5 ${above
          ? 'bottom-full mb-1.5 origin-bottom-left' : 'top-full mt-1.5 origin-top-left'}`}>
          {[-1, 1].map((offset) => index + offset >= 0 && index + offset < count && (
            <button key={offset} type="button" onMouseDown={(e) => e.preventDefault()} onClick={() => step(offset)}
              className="flex h-11 w-full items-center rounded-[8px] px-3 text-small hover:bg-fill active:bg-fill-strong sm:h-9">
              {offset < 0 ? t('上移一位', 'Move up') : t('下移一位', 'Move down')}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

export function AppOrderSettings() {
  const { apps } = useMeta()
  const { order, save } = useAppOrder()
  const [dragging, setDragging] = useState<number | null>(null)
  const cancelDrag = useRef<(() => void) | null>(null)
  const busy = save.isPending || !order.data || order.isError
  const locked = busy || dragging !== null
  const apply = (update: AppOrderUpdate, importing = false) => {
    if (order.data) save.mutate({ account: order.data.account, update, importing })
  }
  const { hash } = useLocation()
  const anchor = useRef<HTMLDivElement>(null)
  const keyboardTarget = useRef<HTMLButtonElement | null>(null)

  // A background refresh may replace the order while a pointer is down.
  useLayoutEffect(() => () => cancelDrag.current?.(), [order.data, apps, busy])

  useLayoutEffect(() => {
    if (hash === '#app-order') {
      anchor.current?.focus({ preventScroll: true })
      anchor.current?.scrollIntoView({ block: 'start' })
    }
  }, [hash])

  // Moving a focused row in the DOM can drop keyboard focus.
  useLayoutEffect(() => {
    const button = keyboardTarget.current
    if (!button || save.isPending) return
    if (document.activeElement === document.body || document.activeElement === button) {
      const next = button.isConnected && !button.disabled ? button : anchor.current
      next?.focus({ preventScroll: true })
      if (next === button) button.scrollIntoView({ block: 'nearest' })
    }
    keyboardTarget.current = null
  }, [save.isPending, order.data])

  const byBundle = new Map(apps.map((app) => [app.bundle, app]))
  // The query remains authoritative. An unsuccessful save automatically drops the preview.
  const pending = save.isPending ? save.variables.update : undefined
  const current = pending && 'app_order' in pending ? pending.app_order : order.data?.app_order
  const ordered = orderApps(apps, current ?? [])
  const follows = pending && 'followed_apps' in pending ? pending.followed_apps : order.data?.followed_apps
  const followed = new Set((follows ?? []).filter((id) => byBundle.has(id)))
  const customized = order.data?.order_customized || order.data?.follows_customized
  const legacy = customized ? [] : legacyPins().filter((id) => byBundle.has(id))

  function move(index: number, offset: number) {
    const next = ordered.map((app) => app.bundle)
    const [bundle] = next.splice(index, 1)
    next.splice(index + offset, 0, bundle)
    apply({ app_order: next })
  }

  function toggleFollow(bundle: string) {
    const next = new Set(followed)
    if (next.has(bundle)) next.delete(bundle)
    else next.add(bundle)
    apply({ followed_apps: [...next] })
  }

  function startDrag(event: ReactPointerEvent<HTMLButtonElement>, index: number, begin: () => void) {
    if (locked || cancelDrag.current || !event.isPrimary || event.button !== 0) return
    cancelDrag.current = dragApp(event, index, () => {
      begin()
      setDragging(index)
    }, (to) => {
      cancelDrag.current = null
      setDragging(null)
      if (to >= 0 && to !== index) move(index, to - index)
    })
  }

  return (
    <div
      id="app-order"
      ref={anchor}
      tabIndex={-1}
      className="scroll-mt-20 focus:outline-none"
      onClickCapture={(e) => {
        if (e.detail === 0 && e.target instanceof HTMLElement) keyboardTarget.current = e.target.closest('button:not([data-drag-handle])')
      }}
    >
      <Card
        title={t('App 排序与关注', 'App order & following')}
        actions={
          <button
            type="button"
            className="press -mr-2 min-h-8 rounded-full px-2 text-small font-medium text-primary enabled:hover:bg-primary-soft disabled:text-text-3"
            disabled={locked || !order.data?.order_customized}
            title={t('恢复默认顺序，保留已关注的 App', 'Restore the default order and keep the apps you follow')}
            onClick={() => apply({ reset_order: true })}
          >
            {t('恢复默认顺序', 'Reset order')}
          </button>
        }
      >
        <p className="-mt-2 mb-2 text-small text-text-2">
          {t('拖动左侧手柄排序，轻点可微调。关注仅用于筛选。', 'Drag a handle to reorder, or tap it to move one place. Following only affects filters.')}
        </p>
        <QueryState loading={order.isPending} error={order.error} onRetry={() => order.refetch()} height={112}>
          {legacy.length > 0 && (
            <div className="my-3 flex flex-wrap items-center gap-2 rounded-sm bg-fill px-3 py-2 text-small">
              <span className="min-w-0 flex-1 basis-60 text-text-2">
                {t('按此浏览器的旧顺序排列并关注 ', 'Import this browser’s previous order and follow ')}
                {legacy.map((id) => byBundle.get(id)!.name).join(t('、', ', '))}
                {t('。', '.')}
              </span>
              <button type="button" className="press h-9 px-2 font-medium text-primary disabled:opacity-40"
                disabled={locked} onClick={() => apply({ app_order: orderApps(apps, legacy).map((app) => app.bundle), followed_apps: legacy }, true)}>
                {t('导入', 'Import')}
              </button>
            </div>
          )}
          <fieldset className="min-w-0" disabled={busy} aria-busy={save.isPending}>
            {/* Scroll anchoring can pull the dropped row offscreen after a long drag. */}
            <ol className={dragging !== null ? 'cursor-grabbing select-none' : undefined} style={{ overflowAnchor: 'none' }}>
              {ordered.map((app, index) => {
                const isFollowed = followed.has(app.bundle)
                const action = isFollowed ? t(`取消关注 ${app.name}`, `Unfollow ${app.name}`) : t(`关注 ${app.name}`, `Follow ${app.name}`)
                return (
                  <li key={app.bundle} className={`flex min-h-12 items-center gap-1.5 border-b border-border py-1 last:border-0 max-[375px]:gap-1 sm:gap-3 ${dragging === index
                    ? 'relative z-10 rounded-sm bg-surface shadow-pop ring-1 ring-primary/50'
                    : dragging !== null ? 'motion-safe:transition-transform motion-safe:duration-150' : ''}`}>
                    {ordered.length > 1 && (
                      <OrderHandle app={app} index={index} count={ordered.length} dragging={dragging}
                        onDrag={(event, begin) => startDrag(event, index, begin)}
                        onStep={(offset, handle) => {
                          if (locked || cancelDrag.current) return
                          keyboardTarget.current = handle
                          move(index, offset)
                        }} />
                    )}
                    <AppIcon app={app} size={28} />
                    <span className="min-w-0 flex-1 truncate text-body font-medium" title={app.name}>{app.name}</span>
                    <button
                      type="button"
                      disabled={dragging !== null}
                      aria-label={action}
                      aria-pressed={isFollowed}
                      title={action}
                      onClick={() => toggleFollow(app.bundle)}
                      className="press group flex h-11 w-24 shrink-0 items-center justify-center rounded-full max-[390px]:-mr-2 max-[390px]:w-11 sm:h-9"
                    >
                      <span className={`inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-full text-small font-medium transition-ui max-[390px]:w-8 ${isFollowed ? 'bg-primary-soft text-primary' : 'text-text-2 group-hover:bg-fill'}`}>
                        <Star size={16} strokeWidth={1.75} fill={isFollowed ? 'currentColor' : 'none'} aria-hidden />
                        <span className="max-[390px]:sr-only">{isFollowed ? t('已关注', 'Following') : t('关注', 'Follow')}</span>
                      </span>
                    </button>
                  </li>
                )
              })}
            </ol>
          </fieldset>
          <div className="mt-2 flex min-h-9 flex-wrap items-center justify-between gap-2 text-small">
            {save.isError ? (
              <div role="alert" className="flex items-center gap-2 text-danger">
                {t('保存失败', 'Could not save')}
                {(!save.variables.importing || !customized) && (
                  <button type="button" disabled={locked} className="press h-9 px-2 font-medium text-primary" onClick={() => save.mutate(save.variables)}>
                    {t('重试', 'Retry')}
                  </button>
                )}
              </div>
            ) : (
              <span role="status" className="text-text-2">
                {save.isPending ? t('正在保存…', 'Saving…') : t(`已关注 ${followed.size} 款 App`, `Following ${followed.size} ${followed.size === 1 ? 'app' : 'apps'}`)}
              </span>
            )}
            {followed.size > 0 && (
              <button type="button" className="press h-9 px-2 font-medium text-primary disabled:opacity-40"
                disabled={locked} onClick={() => apply({ followed_apps: [] })}>
                {t('取消全部关注', 'Unfollow all')}
              </button>
            )}
          </div>
        </QueryState>
      </Card>
    </div>
  )
}
