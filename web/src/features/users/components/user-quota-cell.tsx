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
import { useTranslation } from 'react-i18next'

import { QuotaDetailsPopover } from '@/components/quota-details-popover'
import { StatusBadge } from '@/components/status-badge'
import {
  formatQuotaWithCurrency,
  formatUSDAmount,
  getCurrencyDisplay,
} from '@/lib/currency'
import { cn } from '@/lib/utils'
import { useSystemConfigStore } from '@/stores/system-config-store'

type UserQuotaCellProps = {
  remaining: number
  used: number
  /** The wallet of a user who pays in USD, in dollars */
  usd?: { balance?: string; used?: string }
}

function WalletLines(props: {
  balance: string
  used: string
  remaining: number
}) {
  const { t } = useTranslation()
  return (
    <>
      <span
        className={cn(
          props.remaining < 0 && 'text-destructive',
          props.remaining === 0 && 'text-muted-foreground'
        )}
      >
        {props.balance}
      </span>
      <span
        data-table-text='secondary'
        className='text-muted-foreground flex items-baseline gap-1 text-xs font-normal'
      >
        <span>{t('Used amount')}</span>
        <span>{props.used}</span>
      </span>
    </>
  )
}

export function UserQuotaCell(props: UserQuotaCellProps) {
  const { t } = useTranslation()
  useSystemConfigStore((state) => state.config.currency)

  const { meta: currency } = getCurrencyDisplay()
  const quotaUnit = currency.kind === 'tokens' ? t('Tokens') : currency.symbol
  const hasQuota = props.remaining !== 0 || props.used !== 0
  const formattedRemaining = formatQuotaWithCurrency(props.remaining, {
    showSymbol: false,
  })
  const formattedUsed = formatQuotaWithCurrency(props.used, {
    showSymbol: false,
  })
  const usdBalance = formatUSDAmount(props.usd?.balance)
  const usdUsed = formatUSDAmount(props.usd?.used)
  const summary = []
  const details = [
    { label: t('Available Balance'), value: formattedRemaining },
    { label: t('Total Used'), value: formattedUsed },
  ]
  if (hasQuota) {
    summary.push(
      `${t('Available Balance')} ${formattedRemaining}; ${t('Used amount')} ${formattedUsed}`
    )
  }
  if (props.usd) {
    summary.push(
      `${t('USD Balance')} ${usdBalance}; ${t('USD Used Quota')} ${usdUsed}`
    )
    details.push(
      { label: t('USD Balance'), value: usdBalance },
      { label: t('USD Used Quota'), value: usdUsed }
    )
  }

  return (
    <QuotaDetailsPopover
      title={`${t('Quota')} (${quotaUnit})`}
      triggerLabel={summary.join('; ') || t('No Quota')}
      details={details}
    >
      {summary.length > 0 ? (
        <span className='grid min-w-0 grid-cols-1 gap-y-1 text-sm tabular-nums'>
          {hasQuota && (
            <WalletLines
              balance={formattedRemaining}
              used={formattedUsed}
              remaining={props.remaining}
            />
          )}
          {props.usd && (
            <WalletLines
              balance={usdBalance}
              used={usdUsed}
              remaining={Number(props.usd.balance)}
            />
          )}
        </span>
      ) : (
        <StatusBadge
          label={t('No Quota')}
          variant='neutral'
          copyable={false}
          className='-ml-1.5 font-normal'
        />
      )}
    </QuotaDetailsPopover>
  )
}
