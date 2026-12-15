/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { zodResolver } from '@hookform/resolvers/zod'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard'

import {
  createBalanceMonitorSite,
  loginBalanceMonitorSite,
  updateBalanceMonitorSite,
} from '../api'
import {
  BALANCE_MONITOR_CREDENTIAL_SCRIPT,
  BALANCE_MONITOR_SITE_KINDS,
  BALANCE_MONITOR_UNITS,
  balanceMonitorQueryKeys,
} from '../lib'
import {
  balanceMonitorSiteFormSchema,
  type BalanceMonitorSite,
  type BalanceMonitorSiteFormValues,
  type BalanceMonitorSitePayload,
} from '../types'

const EMPTY_FORM: BalanceMonitorSiteFormValues = {
  name: '',
  base_url: '',
  kind: 'newapi',
  unit: 'cny',
  cny_per_usd: '',
  credential: '',
  user_id: 0,
  remark: '',
  enabled: true,
}

export function SiteMutateDialog(props: {
  open: boolean
  onOpenChange: (open: boolean) => void
  site: BalanceMonitorSite | null
  siteRate?: number
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const { copyToClipboard } = useCopyToClipboard()
  const site = props.site
  const form = useForm<BalanceMonitorSiteFormValues>({
    resolver: zodResolver(balanceMonitorSiteFormSchema),
    defaultValues: EMPTY_FORM,
  })
  const baseUrl = form.watch('base_url')
  const kind = form.watch('kind')
  const unit = form.watch('unit')
  const credential = form.watch('credential')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const supportsLogin = kind === 'newapi' || kind === 'oneapi'
  // New API 系的余额是美元额度，其他类型只有单位选 USD 时才需要折成人民币。
  const convertsFromUsd = supportsLogin || unit === 'usd'
  // Sub2API 可以不填凭据：采样时用绑定渠道的 API Key 查余额。
  const credentialRequired = !site && kind !== 'sub2api'
  let credentialPlaceholder =
    '{"access_token":"...","cookie":"...","user_id":1}'
  if (site) {
    credentialPlaceholder = t('Leave blank to keep the saved credential')
  } else if (kind === 'sub2api') {
    credentialPlaceholder = 'sk-...'
  }

  useEffect(() => {
    if (!props.open) return
    setUsername('')
    setPassword('')
    form.reset(
      site
        ? {
            name: site.name,
            base_url: site.base_url,
            kind: site.kind,
            unit: site.unit,
            cny_per_usd: site.cny_per_usd ? String(site.cny_per_usd) : '',
            credential: '',
            user_id: site.user_id,
            remark: site.remark ?? '',
            enabled: site.enabled,
          }
        : EMPTY_FORM
    )
  }, [props.open, site, form])

  const save = useMutation({
    mutationFn: async (values: BalanceMonitorSiteFormValues) => {
      const payload: BalanceMonitorSitePayload = {
        name: values.name,
        base_url: values.base_url,
        kind: values.kind,
        unit: values.unit,
        cny_per_usd: Number(values.cny_per_usd),
        access_token: values.credential.trim() || undefined,
        user_id: values.user_id || undefined,
        remark: values.remark,
        enabled: values.enabled,
        channel_ids: site?.channel_ids ?? [],
      }
      return site
        ? updateBalanceMonitorSite(site.id, payload)
        : createBalanceMonitorSite(payload)
    },
    onSuccess: async () => {
      await client.invalidateQueries({
        queryKey: balanceMonitorQueryKeys.state,
      })
      toast.success(site ? t('Upstream updated') : t('Upstream added'))
      props.onOpenChange(false)
    },
  })

  // The gateway signs in with the account once and fills in the access token
  // the upstream generates; the password is cleared and never saved.
  const login = useMutation({
    mutationFn: () =>
      loginBalanceMonitorSite({
        base_url: baseUrl.trim(),
        kind,
        username: username.trim(),
        password,
      }),
    onSuccess: (result) => {
      form.setValue(
        'credential',
        JSON.stringify({
          access_token: result.access_token,
          user_id: result.user_id,
        })
      )
      form.setValue('user_id', result.user_id)
      form.clearErrors('credential')
      setPassword('')
      toast.success(t('Credential filled in. Save to finish.'))
    },
  })

  const submit = form.handleSubmit((values) => {
    if (credentialRequired && !values.credential.trim()) {
      form.setError('credential', {
        message: t('Paste the upstream credential'),
      })
      return
    }
    save.mutate(values)
  })

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={site ? t('Edit upstream') : t('Add upstream')}
      description={t(
        'The gateway signs in to the upstream every 5 minutes to sample the balance.'
      )}
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            disabled={save.isPending}
            onClick={() => props.onOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='submit'
            form='balance-monitor-site-form'
            disabled={save.isPending}
          >
            {save.isPending ? t('Saving...') : t('Save')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id='balance-monitor-site-form'
          className='space-y-4'
          onSubmit={submit}
        >
          <div className='grid gap-4 sm:grid-cols-2'>
            <FormField
              control={form.control}
              name='name'
              render={({ field }) => (
                <FormItem>
                  <FormLabel required>{t('Name')}</FormLabel>
                  <FormControl>
                    <Input maxLength={64} placeholder='Sub2API' {...field} />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name='base_url'
              render={({ field }) => (
                <FormItem>
                  <FormLabel required>{t('Upstream URL')}</FormLabel>
                  <FormControl>
                    <Input
                      inputMode='url'
                      placeholder='https://api.example.com'
                      {...field}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          </div>

          <div className='grid gap-4 sm:grid-cols-2'>
            <FormField
              control={form.control}
              name='kind'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Upstream type')}</FormLabel>
                  <FormControl>
                    <Select
                      items={BALANCE_MONITOR_SITE_KINDS}
                      value={field.value}
                      onValueChange={(value) => {
                        if (typeof value === 'string') field.onChange(value)
                      }}
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {BALANCE_MONITOR_SITE_KINDS.map((item) => (
                          <SelectItem key={item.value} value={item.value}>
                            {item.label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name='unit'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Balance unit')}</FormLabel>
                  <FormControl>
                    <Select
                      items={BALANCE_MONITOR_UNITS}
                      value={field.value}
                      onValueChange={(value) => {
                        if (typeof value === 'string') field.onChange(value)
                      }}
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {BALANCE_MONITOR_UNITS.map((item) => (
                          <SelectItem key={item.value} value={item.value}>
                            {item.label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </FormControl>
                  <FormDescription>
                    {t(
                      'New API balances are converted from quota. This unit applies to Sub2API and Generic.'
                    )}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
          </div>

          {convertsFromUsd && (
            <FormField
              control={form.control}
              name='cny_per_usd'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Recharge price (CNY per USD)')}</FormLabel>
                  <FormControl>
                    <Input
                      type='number'
                      step='any'
                      inputMode='decimal'
                      placeholder={props.siteRate ? String(props.siteRate) : ''}
                      {...field}
                    />
                  </FormControl>
                  <FormDescription>
                    {t(
                      'What you actually pay for 1 USD of balance on this upstream. Leave empty to use the site exchange rate.'
                    )}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
          )}

          <FormField
            control={form.control}
            name='credential'
            render={({ field }) => (
              <FormItem>
                <FormLabel required={credentialRequired}>
                  {t('Credential')}
                </FormLabel>
                <FormControl>
                  <Textarea
                    rows={3}
                    className='font-mono text-xs'
                    placeholder={credentialPlaceholder}
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          {(!site || !site.has_token || credential.trim() === '') &&
          supportsLogin ? (
            <div className='bg-muted/40 space-y-3 rounded-lg border p-3 text-xs'>
              <p className='font-medium'>
                {t('Sign in to the upstream to fill in the credential')}
              </p>
              <div className='grid gap-2 sm:grid-cols-2'>
                <Input
                  aria-label={t('Upstream username')}
                  placeholder={t('Upstream username')}
                  autoComplete='off'
                  value={username}
                  onChange={(event) => setUsername(event.target.value)}
                />
                <Input
                  type='password'
                  aria-label={t('Upstream password')}
                  placeholder={t('Upstream password')}
                  autoComplete='new-password'
                  value={password}
                  onChange={(event) => setPassword(event.target.value)}
                />
              </div>
              <Button
                type='button'
                size='sm'
                disabled={
                  !baseUrl.trim() ||
                  !username.trim() ||
                  !password ||
                  login.isPending
                }
                onClick={() => login.mutate()}
              >
                {login.isPending ? t('Signing in...') : t('Get credential')}
              </Button>
              <p className='text-muted-foreground'>
                {t(
                  'The password is only used to get the credential and is not saved. On older New API upstreams, the access token the account generated before stops working.'
                )}
              </p>
            </div>
          ) : null}

          {(!site || !site.has_token || credential.trim() === '') &&
          kind === 'sub2api' ? (
            <div className='bg-muted/40 space-y-2 rounded-lg border p-3 text-xs'>
              <p className='font-medium'>{t('How to get the credential')}</p>
              <ol className='text-muted-foreground list-decimal space-y-1 ps-4'>
                <li>{t('Open the upstream site and sign in')}</li>
                <li>
                  {t(
                    'Create an API key with no quota limit or IP restriction on the upstream API keys page and copy it'
                  )}
                </li>
                <li>{t('Paste the API key below')}</li>
              </ol>
              <p className='text-muted-foreground'>
                {t(
                  'Leave it blank to read the balance with the API keys of the bound channels. Sign-in tokens copied from the browser expire in about 24 hours.'
                )}
              </p>
              <Button
                type='button'
                variant='outline'
                size='sm'
                disabled={!baseUrl.trim()}
                onClick={() =>
                  window.open(baseUrl.trim(), '_blank', 'noopener')
                }
              >
                {t('Open upstream')}
              </Button>
            </div>
          ) : null}

          {(!site || !site.has_token || credential.trim() === '') &&
          !supportsLogin &&
          kind !== 'sub2api' ? (
            <div className='bg-muted/40 space-y-2 rounded-lg border p-3 text-xs'>
              <p className='font-medium'>{t('How to get the credential')}</p>
              <ol className='text-muted-foreground list-decimal space-y-1 ps-4'>
                <li>{t('Open the upstream site and sign in')}</li>
                <li>
                  {t(
                    'Copy the script, open the browser console on the upstream page (F12), paste it and press Enter'
                  )}
                </li>
                <li>{t('Paste the copied JSON below')}</li>
              </ol>
              <div className='flex flex-wrap items-center gap-2 pt-1'>
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  disabled={!baseUrl.trim()}
                  onClick={() =>
                    window.open(baseUrl.trim(), '_blank', 'noopener')
                  }
                >
                  {t('Open upstream')}
                </Button>
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  onClick={() =>
                    void copyToClipboard(BALANCE_MONITOR_CREDENTIAL_SCRIPT)
                  }
                >
                  {t('Copy script')}
                </Button>
              </div>
            </div>
          ) : null}

          <FormField
            control={form.control}
            name='user_id'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('User ID')}</FormLabel>
                <FormControl>
                  <Input
                    type='number'
                    min={0}
                    placeholder='0'
                    value={field.value || ''}
                    onChange={(event) =>
                      field.onChange(Number(event.target.value) || 0)
                    }
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'Only needed for New API when the pasted credential has no user_id.'
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='remark'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Remark')}</FormLabel>
                <FormControl>
                  <Input maxLength={255} {...field} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='enabled'
            render={({ field }) => (
              <FormItem className='flex items-center justify-between gap-4 rounded-lg border p-3'>
                <div className='space-y-0.5'>
                  <FormLabel>{t('Enable sampling')}</FormLabel>
                  <FormDescription>
                    {t(
                      'Disabled upstreams keep their history but are not sampled.'
                    )}
                  </FormDescription>
                </div>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </FormItem>
            )}
          />
        </form>
      </Form>
    </Dialog>
  )
}
