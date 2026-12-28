import type { KeyboardEvent } from 'react';
import type { ComposerModelOption } from './useComposerModelOptions';
import type { RouteModelChoice } from './routeModelChoice';
import { activateComposerModelOption, canSelectComposerModel } from './composerModelOption';
import { releaseDateOf } from './modelLineGroups';
import { composerModelNote, composerModelReason } from './composerModelReason';
import { imageInputCaption } from '../bridge/modelCapabilities';

export function ComposerModelChoiceRow({ option, selected, duplicateDisplayLabel = false, facts, optionRef, onNavigate, onSelect }: {
  readonly option: ComposerModelOption; readonly selected: boolean;
  readonly duplicateDisplayLabel?: boolean;
  /** Context length and price line. */
  readonly facts?: string;
  readonly optionRef?: (node: HTMLButtonElement | null) => void;
  readonly onNavigate: (event: KeyboardEvent<HTMLButtonElement>, option: ComposerModelOption) => void;
  readonly onSelect: (choice: RouteModelChoice, key: string) => void;
}) {
  const choose = () => { activateComposerModelOption(option, onSelect); };
  const released = releaseDateOf(option);
  // A pool row (a saved pool or Auto) is not one model: it has no release date or image facts of its own.
  const model = !option.routeModel?.pool_id;
  // A row states what is known: a model with no published release date says nothing about it.
  const chronology = model && released ? `Released · ${released.slice(0, 10)}` : '';
  const caption = [facts, chronology,
    // Only the unusual mode is named. "Ordinary" is the host's word for every other row and tells the operator nothing.
    option.mode === 'native_agent' ? 'Native agent' : '',
    option.modelId && model ? imageInputCaption(option.capabilities, option.routeModel?.route_type_id) : '',
    duplicateDisplayLabel && option.modelId ? `Model ID: ${option.modelId}` : option.modelId !== option.label ? option.modelId : '',
    composerModelReason(option.unavailableReason) ?? composerModelNote(option.modelNote)].filter(Boolean).join(' · ');
  return <button type="button" className="gormlinComposer__modelChoice" tabIndex={0}
    aria-pressed={selected} aria-disabled={!canSelectComposerModel(option)}
    title={option.detail}
    ref={optionRef} onClick={choose} onKeyDown={(event) => onNavigate(event, option)}>
    <span className="gormlinComposer__modelOptionName">
      {option.modelId && option.shortname && <><span className="gormlinComposer__modelPrefix">{option.shortname} ·</span>{' '}<wbr /></>}
      <span className="gormlinComposer__modelChoiceName">{option.label}</span>
    </span>
    {caption && <span className="gormlinComposer__modelOptionMeta">{caption}</span>}
  </button>;
}
