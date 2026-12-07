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

import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'

import type { ModelResult } from '../types'
import { StateIcon } from './check-state'

export function ModelPanel(props: { models: ModelResult[] | undefined }) {
  const { t } = useTranslation()
  if (!props.models || props.models.length === 0) return null
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('Model availability')}</CardTitle>
      </CardHeader>
      <CardContent>
        <ul className='divide-y'>
          {props.models.map((result) => (
            <li
              key={result.model}
              className='flex items-center gap-2.5 py-2 first:pt-0 last:pb-0'
            >
              <StateIcon state={result.available ? 'pass' : 'fail'} />
              <span className='min-w-0 flex-1 truncate font-mono text-xs'>
                {result.model}
              </span>
              <span
                title={result.error}
                className='text-muted-foreground max-w-[50%] truncate text-xs tabular-nums'
              >
                {result.available ? `${result.latency_ms} ms` : result.error}
              </span>
            </li>
          ))}
        </ul>
      </CardContent>
    </Card>
  )
}
