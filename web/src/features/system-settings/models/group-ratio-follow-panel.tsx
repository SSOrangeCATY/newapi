import { useQuery } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { api } from '@/lib/api'
import {
  getServerErrorMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'

type Mode = 'fixed' | 'percent' | 'increment'
type Rule = {
  mode: Mode
  value: string
  connection: string
  upstream_group: string
  interval_seconds: number
  paused: boolean
  revision: number
}
type SavedRule = Rule & {
  group: string
  effective: string
  last_upstream: string
  last_computed: string
  last_success: number
  last_error: string
}
type Connection = { name: string; group: string }
type Status = {
  groups: Record<string, number>
  rules: SavedRule[]
  connections: Connection[] | null
  connection_error: string
}
type Preview = { upstream: string; computed: string }
type Result<T> = { success: boolean; message?: string; data: T }
const endpoint = '/api/group-ratio-follow'

export function GroupRatioFollowPanel() {
  const { t } = useTranslation()
  const id = useId()
  const [selected, setSelected] = useState('')
  const { data, error, refetch } = useQuery({
    queryKey: ['ptcrys-group-follow'],
    queryFn: async () =>
      requireServerSuccess((await api.get<Result<Status>>(endpoint)).data).data,
    refetchInterval: 15000,
  })
  const groups = Object.keys(data?.groups ?? {})
    .filter((g) => g !== 'auto')
    .sort()
  const rule = data?.rules.find((r) => r.group === selected)

  return (
    <section className='space-y-3 rounded-lg border p-4'>
      <h3 className='text-sm font-semibold'>{t('Group ratio following')}</h3>
      <p className='text-muted-foreground text-sm'>
        {t(
          'Existing groups keep their current rates until configured here. This sets the base rate, not the top-up rate or special user rates.'
        )}
      </p>
      {error && (
        <p role='alert' className='text-destructive text-sm'>
          {getServerErrorMessage(error)}
        </p>
      )}
      {data?.connection_error && (
        <p role='alert' className='text-destructive text-sm'>
          {t(data.connection_error)}
        </p>
      )}
      <Label htmlFor={`${id}-group`}>{t('Group')}</Label>
      <Select
        value={selected || null}
        onValueChange={(v) => setSelected(v ?? '')}
      >
        <SelectTrigger id={`${id}-group`}>
          <SelectValue placeholder={t('Select a group')} />
        </SelectTrigger>
        <SelectContent>
          {groups.map((group) => (
            <SelectItem value={group} key={group}>
              {group}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      {data && groups.includes(selected) && (
        <RuleEditor
          key={`${selected}:${rule?.revision ?? 0}`}
          group={selected}
          saved={rule}
          effective={String(data.groups[selected])}
          connections={data.connections ?? []}
          refresh={async () => {
            await refetch()
          }}
        />
      )}
    </section>
  )
}

function RuleEditor({
  group,
  saved,
  effective,
  connections,
  refresh,
}: {
  group: string
  saved?: SavedRule
  effective: string
  connections: Connection[]
  refresh: () => Promise<void>
}) {
  const { t } = useTranslation()
  const id = useId()
  const [rule, setRule] = useState<Rule>(() =>
    saved
      ? {
          mode: saved.mode,
          value: saved.value,
          connection: saved.connection,
          upstream_group: saved.upstream_group,
          interval_seconds: saved.interval_seconds,
          paused: saved.paused,
          revision: saved.revision,
        }
      : {
          mode: 'fixed',
          value: effective,
          connection: '',
          upstream_group: '',
          interval_seconds: 300,
          paused: false,
          revision: 0,
        }
  )
  const [preview, setPreview] = useState<Preview>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [localSaved, setLocalSaved] = useState<SavedRule>()
  const follow = rule.mode !== 'fixed'
  const unchanged =
    !!saved &&
    rule.mode === saved.mode &&
    rule.value === saved.value &&
    rule.connection === saved.connection &&
    rule.upstream_group === saved.upstream_group &&
    rule.interval_seconds === saved.interval_seconds &&
    rule.paused === saved.paused
  const current =
    localSaved && localSaved.revision > (saved?.revision ?? 0)
      ? localSaved
      : saved
  const url = `${endpoint}/${encodeURIComponent(group)}`
  const change = (patch: Partial<Rule>) => {
    setRule((old) => ({ ...old, ...patch }))
    setPreview(undefined)
    setError('')
  }
  const action = async (op: 'preview' | 'save' | 'sync' | 'pause') => {
    setBusy(true)
    setError('')
    try {
      if (op === 'preview') {
        setPreview(undefined)
        const res = await api.post<Result<Preview>>(`${url}/preview`, rule)
        setPreview(requireServerSuccess(res.data).data)
      } else {
        const res =
          op === 'sync'
            ? await api.post<Result<SavedRule>>(`${url}/sync`)
            : await api.put<Result<SavedRule>>(url, {
                ...rule,
                paused: op === 'pause',
              })
        setLocalSaved(requireServerSuccess(res.data).data)
        await refresh()
      }
    } catch (err) {
      setError(getServerErrorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className='space-y-3'>
      <div className='grid gap-3 sm:grid-cols-2'>
        <div className='space-y-1'>
          <Label htmlFor={`${id}-mode`}>{t('Rate mode')}</Label>
          <Select
            value={rule.mode}
            disabled={busy}
            onValueChange={(mode) => {
              if (mode)
                change({
                  mode,
                  value: mode === 'fixed' ? effective : '',
                  paused: false,
                })
            }}
          >
            <SelectTrigger id={`${id}-mode`}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value='fixed'>{t('Fixed ratio')}</SelectItem>
              <SelectItem value='percent'>
                {t('Follow with percentage markup')}
              </SelectItem>
              <SelectItem value='increment'>
                {t('Follow with fixed increment')}
              </SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div className='space-y-1'>
          <Label htmlFor={`${id}-value`}>
            {t(
              rule.mode === 'percent'
                ? 'Markup (%)'
                : rule.mode === 'increment'
                  ? 'Increment (x)'
                  : 'Fixed ratio (x)'
            )}
          </Label>
          <Input
            id={`${id}-value`}
            inputMode='decimal'
            value={rule.value}
            disabled={busy}
            onChange={(e) => change({ value: e.target.value })}
          />
        </div>
        {follow && (
          <>
            <div className='space-y-1'>
              <Label htmlFor={`${id}-upstream`}>
                {t('Upstream connection')}
              </Label>
              <Select
                value={rule.connection || null}
                disabled={busy}
                onValueChange={(name) =>
                  change({
                    connection: name ?? '',
                    upstream_group:
                      connections.find((c) => c.name === name)?.group ?? '',
                  })
                }
              >
                <SelectTrigger id={`${id}-upstream`}>
                  <SelectValue placeholder={t('Select a connection')} />
                </SelectTrigger>
                <SelectContent>
                  {connections.map((c) => (
                    <SelectItem key={c.name} value={c.name}>
                      {c.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label htmlFor={`${id}-upstream-group`}>
                {t('Upstream group')}
              </Label>
              <Input
                id={`${id}-upstream-group`}
                value={rule.upstream_group}
                readOnly
              />
            </div>
            <div className='space-y-1'>
              <Label htmlFor={`${id}-seconds`}>
                {t('Sync interval (seconds)')}
              </Label>
              <Input
                id={`${id}-seconds`}
                type='number'
                min={30}
                max={86400}
                value={rule.interval_seconds || ''}
                disabled={busy}
                onChange={(e) =>
                  change({ interval_seconds: Number(e.target.value) })
                }
              />
            </div>
          </>
        )}
      </div>
      <dl className='grid gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr]'>
        <dt>{t('Current effective ratio')}</dt>
        <dd>
          {effective}x{current?.paused ? ` · ${t('Paused')}` : ''}
        </dd>
        <dt>{t('Last upstream ratio')}</dt>
        <dd>{current?.last_upstream ? `${current.last_upstream}x` : '—'}</dd>
        <dt>{t('Last calculated ratio')}</dt>
        <dd>{current?.last_computed ? `${current.last_computed}x` : '—'}</dd>
        <dt>{t('Last successful sync')}</dt>
        <dd>
          {current?.last_success
            ? new Date(current.last_success * 1000).toLocaleString()
            : '—'}
        </dd>
        <dt>{t('Last sync error')}</dt>
        <dd>{current?.last_error ? t(current.last_error) : '—'}</dd>
      </dl>
      {preview && (
        <p role='status' className='text-sm'>
          {t('Preview')}: {preview.upstream ? `${preview.upstream}x → ` : ''}
          {preview.computed}x
        </p>
      )}
      {error && (
        <p role='alert' className='text-destructive text-sm'>
          {error}
        </p>
      )}
      <div className='flex flex-wrap gap-2'>
        <Button
          type='button'
          variant='outline'
          disabled={busy || !rule.value || (follow && !rule.connection)}
          onClick={() => void action('preview')}
        >
          {t('Preview')}
        </Button>
        <Button
          type='button'
          disabled={busy || !preview}
          onClick={() => void action('save')}
        >
          {t(current?.paused && unchanged ? 'Resume sync' : 'Save rate')}
        </Button>
        {unchanged && follow && !current?.paused && (
          <>
            <Button
              type='button'
              variant='outline'
              disabled={busy}
              onClick={() => void action('sync')}
            >
              {t('Sync now')}
            </Button>
            <Button
              type='button'
              variant='outline'
              disabled={busy}
              onClick={() => void action('pause')}
            >
              {t('Pause sync')}
            </Button>
          </>
        )}
      </div>
    </div>
  )
}
