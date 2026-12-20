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
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { updateAccount, type UsdAccount, type UsdUpdate } from '../api'
import {
  creditSchema,
  ratesSchema,
  type Credit,
  type RateForm,
} from '../lib/forms'

type AdminFormsProps = {
  account: UsdAccount
  id: number
  username: string
}

export function AdminForms(props: AdminFormsProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const client = useQueryClient()
  const [pending, setPending] = useState<UsdUpdate | null>(null)
  const { account } = props
  const rates = useForm<RateForm, unknown, { percentages: (number | '')[] }>({
    resolver: zodResolver(ratesSchema),
    defaultValues: {
      percentages: account.groups.map((group) =>
        Object.hasOwn(account.rates, group)
          ? String(account.rates[group] / 100)
          : ''
      ),
    },
  })
  const credit = useForm<Credit>({
    resolver: zodResolver(creditSchema),
    defaultValues: { amount: '', receipt: '' },
  })

  const mutation = useMutation({
    mutationFn: (update: UsdUpdate) => updateAccount(props.id, update),
    retry: false,
    onSuccess: async (_, update) => {
      if ('receipt' in update) credit.reset()
      toast.success(t('Success'))
      await client.invalidateQueries({ queryKey: ['usd-billing', props.id] })
    },
    onSettled: () => setPending(null),
  })
  const submitRates = rates.handleSubmit(({ percentages }) => {
    const values = Object.fromEntries(
      account.groups.flatMap((group, index) => {
        const bps = percentages[index]
        return bps ? [[group, bps]] : []
      })
    )
    if (!account.enabled && Object.keys(values).length === 0) {
      rates.setError('root', { type: 'required' })
      return
    }
    setPending({ version: account.version, rates: values })
  })
  const title = account.enabled ? t('Save changes') : t('Enable USD billing')
  const isCredit = pending && 'receipt' in pending
  const disabled = mutation.isPending
  const obsoleteGroups = Object.keys(account.rates).filter(
    (group) => !account.groups.includes(group)
  )
  const ratesChanged = rates.formState.isDirty || obsoleteGroups.length > 0

  return (
    <>
      <form className='space-y-3' onSubmit={submitRates}>
        <h3 className='font-medium'>{t('Share of official USD price')}</h3>
        <p className='text-muted-foreground text-sm'>
          {t(
            '25% means pay 25%, with no other discounts. Leave a group blank to block it.'
          )}
        </p>
        <div className='grid gap-3 sm:grid-cols-2'>
          {account.groups.map((group, index) => {
            const invalid = Boolean(rates.formState.errors.percentages?.[index])
            const id = `usd-group-${index}`
            return (
              <div className='space-y-1.5' key={group}>
                <Label htmlFor={id} className='break-all'>
                  {group} (%)
                </Label>
                <Input
                  id={id}
                  inputMode='decimal'
                  {...rates.register(`percentages.${index}`)}
                  aria-invalid={invalid}
                  aria-describedby={invalid ? `${id}-error` : undefined}
                />
                {invalid && (
                  <p
                    id={`${id}-error`}
                    className='text-destructive text-xs'
                    role='alert'
                  >
                    {t('Enter 0.01–100 with up to two decimal places.')}
                  </p>
                )}
              </div>
            )
          })}
        </div>
        {rates.formState.errors.root && (
          <p className='text-destructive text-sm' role='alert'>
            {t('Set at least one group rate to enable USD billing.')}
          </p>
        )}
        <Button
          type='submit'
          disabled={disabled || (account.enabled && !ratesChanged)}
        >
          {title}
        </Button>
      </form>
      {account.enabled && (
        <form
          className='space-y-3 border-t pt-4'
          onSubmit={credit.handleSubmit((data) => setPending(data))}
        >
          <h3 className='font-medium'>{t('Credit USD')} · 1 U = 1 USD</h3>
          <p className='text-muted-foreground text-sm'>
            {t(
              'Use the same order ID for the same payment. Do not enter secrets.'
            )}
          </p>
          <div className='grid gap-3 sm:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label htmlFor='usd-amount'>{t('Amount')} (U)</Label>
              <Input
                id='usd-amount'
                inputMode='decimal'
                {...credit.register('amount')}
                aria-invalid={!!credit.formState.errors.amount}
                aria-describedby='usd-amount-error'
              />
              {credit.formState.errors.amount && (
                <p
                  id='usd-amount-error'
                  role='alert'
                  className='text-destructive text-xs'
                >
                  {t('Enter 0.01–1,000,000 with up to two decimal places.')}
                </p>
              )}
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='usd-receipt'>{t('Order ID')}</Label>
              <Input
                id='usd-receipt'
                autoComplete='off'
                {...credit.register('receipt')}
                aria-invalid={!!credit.formState.errors.receipt}
                aria-describedby='usd-receipt-error'
              />
              {credit.formState.errors.receipt && (
                <p
                  id='usd-receipt-error'
                  role='alert'
                  className='text-destructive text-xs'
                >
                  {t(
                    'Use 6–64 characters: A–Z, a–z, 0–9, dot, underscore or hyphen.'
                  )}
                </p>
              )}
            </div>
          </div>
          <Button type='submit' variant='outline' disabled={disabled}>
            {t('Credit USD')}
          </Button>
        </form>
      )}
      {mutation.isError && (
        <p role='alert' className='text-destructive text-sm'>
          {t('Refresh and check the ledger before retrying.')}
        </p>
      )}
      <ConfirmDialog
        open={!!pending}
        onOpenChange={(open) => {
          if (!open && !disabled) setPending(null)
        }}
        title={isCredit ? t('Confirm payment received') : title}
        desc={
          <div className='max-h-[50dvh] space-y-2 overflow-auto [overflow-wrap:anywhere]'>
            <strong>
              {props.username} (ID: {props.id})
            </strong>
            {pending && 'receipt' in pending && (
              <>
                <p>
                  {pending.amount} U → {pending.amount} USD
                </p>
                <p>
                  {t('Order ID')}: {pending.receipt}
                </p>
              </>
            )}
            {pending && 'rates' in pending && (
              <>
                {!account.enabled && (
                  <strong className='block'>
                    {t(
                      'You cannot switch back here after enabling USD billing.'
                    )}
                  </strong>
                )}
                <p>
                  {t(
                    'The original wallet stays separate. Funds will not be converted.'
                  )}
                </p>
                <p>{t('Only the listed groups and models can be used.')}</p>
                {obsoleteGroups.length > 0 && (
                  <p className='text-destructive'>
                    {t('Remove')}: {obsoleteGroups.join(', ')}
                  </p>
                )}
                {Object.entries(pending.rates).map(([name, bps]) => (
                  <p key={name}>
                    {name}: {formatNumber(bps / 100, locale)}%
                  </p>
                ))}
                {!Object.keys(pending.rates).length && (
                  <strong className='text-destructive'>
                    {t('No rates: all requests are blocked.')}
                  </strong>
                )}
              </>
            )}
          </div>
        }
        confirmText={t('Confirm')}
        isLoading={disabled}
        handleConfirm={() => {
          if (pending && !disabled) mutation.mutate(pending)
        }}
      />
    </>
  )
}
