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
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'

export function SwitchRow(props: {
  label: string
  hint?: string
  checked: boolean
  disabled?: boolean
  onCheckedChange: (checked: boolean) => void
}) {
  return (
    <Label className='hover:bg-muted/50 has-data-checked:border-primary/30 has-data-checked:bg-primary/5 flex items-start gap-3 rounded-lg border p-3 leading-snug font-normal transition-colors'>
      <Switch
        className='mt-px'
        checked={props.checked}
        disabled={props.disabled}
        onCheckedChange={props.onCheckedChange}
      />
      <span className='min-w-0 flex-1'>
        <span className='block font-medium'>{props.label}</span>
        {props.hint && (
          <span className='text-muted-foreground mt-0.5 block text-xs leading-relaxed'>
            {props.hint}
          </span>
        )}
      </span>
    </Label>
  )
}
