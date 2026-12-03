# Проверенный сценарий: насосная станция

Сценарий целиком на демо-сессии «Убежище 76 — День Возрождения»: насос заклинило, команды терминала насосной станции не выполняются, и игроки чинят насос программой промывки. Каждый вызов здесь проверен на этой версии приложения; вызовы идут по порядку и опираются на предыдущие.

Подстановки — как в `SKILL.md`: `{{authoringRevision}}` и `{{facilityRevision}}` — поля `revisions` из последнего ответа. Устройство `power-grid-main` (резервная сеть) взято из демо; в своей сессии бери ID из `get_facility`.

Всё содержимое сессии видно в браузерах игроков. Почему насос заклинило на самом деле — секрет для заметок карточки ведущего, не для текстов терминала.

## Замысел и проверка на тупики

- Устройство «Насос насосной станции»: «Остановлен» → «Работает» переходом восстановления «Запустить насос»; он требует работающую резервную сеть и снимает неисправность.
- Неисправность «Насос заклинило» активна с начала: блокирует обычные команды на каждом терминале, который ссылается на насос, и подменяет строку состояния.
- Путь восстановления — программа «ПРОМЫВКА-1». Её запускает команда, которая проверяет возможность «запуск программ восстановления», а неисправность её не блокирует. Значит, игроки могут починить насос, пока он заклинен.
- Условие пути — работающая резервная сеть. В демо её запускает команда «Запустить резервную сеть» на терминале смотрителя, так что и это условие достижимо.

## 1. Локация и терминал одним шагом

Неисправность ссылается на блок записи терминала, поэтому терминал, устройство, неисправность и программа создаются в одном шаге.

```json tool=apply_authoring_changes expect=ok
{
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "label": "Насосная станция",
  "changes": [
    {"putDevice": {"device": {
      "id": "water_pump",
      "name": "Насос насосной станции",
      "kind": "FACILITY_DEVICE_KIND_CUSTOM",
      "customKind": "pump",
      "initialStateId": "stopped",
      "states": [{"id": "stopped", "name": "Остановлен"}, {"id": "running", "name": "Работает"}],
      "transitions": [
        {
          "id": "start",
          "name": "Запустить насос",
          "sourceStateId": "stopped",
          "destinationStateId": "running",
          "preconditions": [{"deviceId": "power-grid-main", "stateId": "online"}],
          "conditionEffects": [{"conditionId": "pump_jammed", "active": false}],
          "recovery": true
        },
        {"id": "stop", "name": "Остановить насос", "sourceStateId": "running", "destinationStateId": "stopped"}
      ]
    }}},
    {"putTerminal": {"terminal": {"id": "t_pump_station", "name": "Терминал насосной станции", "hackLevel": 1, "introText": "НАСОСНАЯ СТАНЦИЯ УБЕЖИЩА 76"}}},
    {"putNode": {"terminalId": "t_pump_station", "node": {
      "id": "n_pump_status",
      "name": "СОСТОЯНИЕ НАСОСА",
      "entry": {"blocks": [
        {"id": "b_pump_state", "initialText": "НАСОС: ОСТАНОВЛЕН", "facilityTextVariants": [
          {"when": {"deviceId": "water_pump", "stateId": "running"}, "text": "НАСОС: РАБОТАЕТ"}
        ]},
        {"id": "b_pump_note", "initialText": "Перед запуском проверьте резервную сеть."}
      ]}
    }}},
    {"putNode": {"terminalId": "t_pump_station", "node": {
      "id": "n_pump_flush",
      "name": "Запустить промывку ПРОМЫВКА-1",
      "facilityNameVariants": [{"when": {"deviceId": "water_pump", "stateId": "running"}, "text": "Промывка выполнена"}],
      "command": {
        "text": "Контур промыт. Ротор вращается свободно.",
        "stateChange": {
          "completedName": "Промывка выполнена",
          "confirmationText": "Запустить программу промывки ПРОМЫВКА-1?",
          "facilityAction": {"recoveryProgramId": "pump_flush"}
        }
      }
    }}},
    {"putNode": {"terminalId": "t_pump_station", "node": {
      "id": "n_pump_stop",
      "name": "Остановить насос",
      "availableWhen": {"deviceId": "water_pump", "stateId": "running"},
      "command": {
        "text": "Насос останавливается.",
        "stateChange": {
          "completedName": "Насос остановлен",
          "confirmationText": "Остановить насос насосной станции?",
          "facilityAction": {"transitions": {"transitions": [{"deviceId": "water_pump", "transitionId": "stop"}]}}
        }
      }
    }}},
    {"putNode": {"terminalId": "t_pump_station", "node": {
      "id": "n_pump_pressure",
      "name": "Показать давление",
      "command": {"text": "ДАВЛЕНИЕ В КОНТУРЕ: 0,4 АТМ\nНОРМА: 2,5 АТМ"}
    }}},
    {"putRecoveryProgram": {"program": {
      "id": "pump_flush",
      "name": "ПРОМЫВКА-1",
      "transitions": [{"deviceId": "water_pump", "transitionId": "start"}]
    }}},
    {"putCondition": {"condition": {
      "id": "pump_jammed",
      "name": "Насос заклинило",
      "category": "DIAGNOSTIC_CONDITION_CATEGORY_OFFLINE",
      "device": {"deviceId": "water_pump"},
      "initialActive": true,
      "effects": [
        {"capabilityBlock": {"capability": "FACILITY_CAPABILITY_EXECUTE_COMMAND"}},
        {"recordSubstitution": {"terminalId": "t_pump_station", "blockId": "b_pump_state", "replacementText": "НАСОС: ОШИБКА РОТОРА // ТРЕБУЕТСЯ ПРОМЫВКА"}}
      ],
      "recovery": [{"recoveryProgramId": "pump_flush"}]
    }}}
  ]
}
```

## 2. Посмотреть терминал до и после ремонта

Текущий вид (`current`) — с активной неисправностью: у «Показать давление» и «Остановить насос» в `availabilityRules` есть правило неисправности `pump_jammed` (`PRESENTATION_RULE_KIND_DIAGNOSTIC_CAPABILITY_BLOCK`), а у «Запустить промывку ПРОМЫВКА-1» его нет — путь восстановления доступен. С `condition` и `"active": false` ответ показывает вид после ремонта и отличия: строка состояния вернётся к «НАСОС: ОСТАНОВЛЕН».

```json tool=preview_terminal expect=ok
{
  "terminalId": "t_pump_station",
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "basedOnFacilityRevision": "{{facilityRevision}}",
  "condition": {"conditionId": "pump_jammed", "active": false}
}
```

Вид, когда насос работает:

```json tool=preview_terminal expect=ok
{
  "terminalId": "t_pump_station",
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "basedOnFacilityRevision": "{{facilityRevision}}",
  "deviceState": {"deviceId": "water_pump", "stateId": "running"}
}
```

## 3. Проверить сессию

Проблем нет: у неисправности есть путь восстановления, и все переходы насоса кто-то запускает.

```json tool=check_session expect=ok
{}
```

## 4. Кто зависит от программы

Перед переименованием или удалением программы:

```json tool=inspect_dependencies expect=ok
{"target": {"kind": "FACILITY_ENTITY_KIND_RECOVERY_PROGRAM", "entityId": "pump_flush"}}
```

## Ошибки, которые стоит узнавать

Путь восстановления через переход без `recovery: true` Смотритель отклоняет:

```json tool=apply_authoring_changes expect=REJECTED
{
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "label": "Ремонт насоса остановкой",
  "changes": [
    {"putCondition": {"condition": {
      "id": "pump_jammed",
      "name": "Насос заклинило",
      "category": "DIAGNOSTIC_CONDITION_CATEGORY_OFFLINE",
      "device": {"deviceId": "water_pump"},
      "initialActive": true,
      "effects": [{"capabilityBlock": {"capability": "FACILITY_CAPABILITY_EXECUTE_COMMAND"}}],
      "recovery": [{"transition": {"deviceId": "water_pump", "transitionId": "stop"}}]
    }}}
  ]
}
```

Условие перехода на собственное устройство отклоняется — условия ставят только на другие устройства:

```json tool=apply_authoring_changes expect=REJECTED
{
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "label": "Насос с условием на себя",
  "changes": [
    {"putDevice": {"device": {
      "id": "water_pump",
      "name": "Насос насосной станции",
      "kind": "FACILITY_DEVICE_KIND_CUSTOM",
      "customKind": "pump",
      "initialStateId": "stopped",
      "states": [{"id": "stopped", "name": "Остановлен"}, {"id": "running", "name": "Работает"}],
      "transitions": [
        {"id": "start", "name": "Запустить насос", "sourceStateId": "stopped", "destinationStateId": "running", "recovery": true,
         "conditionEffects": [{"conditionId": "pump_jammed", "active": false}],
         "preconditions": [{"deviceId": "water_pump", "stateId": "stopped"}]},
        {"id": "stop", "name": "Остановить насос", "sourceStateId": "running", "destinationStateId": "stopped"}
      ]
    }}}
  ]
}
```

## Тупик, которого нужно избегать

Если бы неисправность «Насос заклинило» не имела `recovery`, проверка сообщила бы проблему `FINDING_KIND_UNRECOVERABLE_BLOCK`, а карточка ведущего — «нет — тупик». Если бы её путь восстановления запускала обычная команда с прямым переходом `start` на терминале насосной станции, проверка промолчала бы, но игроки упёрлись бы в отказ: эта команда проверяет «выполнение команд», а неисправность его блокирует. Поэтому ремонт идёт через программу восстановления.
