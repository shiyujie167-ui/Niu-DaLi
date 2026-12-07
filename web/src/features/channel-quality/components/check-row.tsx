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
import { ChevronRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

import { CHECK_LABEL_KEYS } from '../lib/catalog'
import type { CheckId, CheckState, QualityCheck } from '../types'
import { ConditionBar, StateIcon } from './check-state'

export function CheckRow(props: {
  id: CheckId
  state: CheckState
  result: QualityCheck | undefined
  onSelect: (id: CheckId) => void
}) {
  const { t } = useTranslation()
  const { result } = props
  return (
    <Button
      variant='ghost'
      disabled={!result}
      onClick={() => props.onSelect(props.id)}
      className={cn(
        'group/row h-auto w-full justify-start gap-2.5 px-1 py-1.5 text-start whitespace-normal disabled:opacity-100',
        props.state === 'running' && 'bg-sky-500/8'
      )}
    >
      <StateIcon state={props.state} className='mt-0.5 self-start' />
      <span className='min-w-0 flex-1'>
        <span className='block truncate'>{t(CHECK_LABEL_KEYS[props.id])}</span>
        {result?.summary && (
          <span className='text-muted-foreground mt-0.5 line-clamp-2 text-xs leading-relaxed font-normal'>
            {t(result.summary.key, result.summary.params)}
          </span>
        )}
        {result?.items && <ConditionBar items={result.items} />}
      </span>
      {result && (
        <ChevronRight
          aria-hidden='true'
          className='text-muted-foreground transition-transform group-hover/row:translate-x-0.5'
        />
      )}
    </Button>
  )
}
