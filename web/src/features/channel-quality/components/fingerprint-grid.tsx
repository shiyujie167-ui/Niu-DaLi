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

import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'

import { CHECK_LABEL_KEYS, FINGERPRINTS } from '../constants'
import { checkState } from '../lib/quality-state'
import type { CheckId, QualityState } from '../types'
import { StateIcon, StatePill } from './check-state'

export function FingerprintGrid(props: {
  state: QualityState
  onSelect: (id: CheckId) => void
}) {
  const { t } = useTranslation()
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('Channel fingerprints')}</CardTitle>
        <CardDescription>
          {t('Select a fingerprint to see its raw evidence.')}
        </CardDescription>
      </CardHeader>
      <CardContent className='grid gap-2.5 sm:grid-cols-2'>
        {FINGERPRINTS.map((id) => {
          const state = checkState(props.state, id)
          const summary = props.state.checks[id]?.summary
          return (
            <Button
              key={id}
              variant='outline'
              disabled={!props.state.checks[id]}
              onClick={() => props.onSelect(id)}
              className='h-auto min-h-20 flex-col items-stretch justify-start gap-1.5 p-3 text-start whitespace-normal disabled:opacity-100'
            >
              <span className='flex items-center gap-2'>
                <StateIcon state={state} />
                <span className='min-w-0 flex-1 truncate font-medium'>
                  {t(CHECK_LABEL_KEYS[id])}
                </span>
                <StatePill state={state} />
              </span>
              <span className='text-muted-foreground line-clamp-2 text-xs leading-relaxed font-normal'>
                {summary ? t(summary.key, summary.params) : '–'}
              </span>
            </Button>
          )
        })}
      </CardContent>
    </Card>
  )
}
