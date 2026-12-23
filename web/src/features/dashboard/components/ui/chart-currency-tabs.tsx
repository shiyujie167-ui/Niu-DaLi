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

import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import type { useChartCurrency } from '@/features/dashboard/hooks/use-chart-currency'
import type { ChartCurrency } from '@/features/dashboard/types'

const CURRENCY_LABEL_KEYS: Record<ChartCurrency, string> = {
  quota: 'Quota',
  usd: 'USD Usage',
}

/** Switches a chart between quota and dollars. Hidden when only one applies. */
export function ChartCurrencyTabs(props: ReturnType<typeof useChartCurrency>) {
  const { t } = useTranslation()
  if (props.currencies.length < 2) return null

  return (
    <Tabs
      value={props.currency}
      onValueChange={(value) => props.setCurrency(value as ChartCurrency)}
      className='shrink-0'
    >
      <TabsList aria-label={t('Currency')}>
        {props.currencies.map((currency) => (
          <TabsTrigger
            key={currency}
            value={currency}
            className='px-2.5 text-xs'
          >
            {t(CURRENCY_LABEL_KEYS[currency])}
          </TabsTrigger>
        ))}
      </TabsList>
    </Tabs>
  )
}
