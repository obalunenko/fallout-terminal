package agent

import (
	"maps"
	"slices"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// MetaMaxResultSizeChars is the tool _meta key that raises Claude Code's
// result-size budget for tools whose results can be large.
const MetaMaxResultSizeChars = "anthropic/maxResultSizeChars"

// maxDescriptionRunes caps a tool description, well under Claude Code's
// 4 096-character limit.
const maxDescriptionRunes = 1500

// ConfirmationRule names one rule A–G of contracts/agent-tools.md
// § Confirmation rules. A call needs the GM's confirmation when any rule its
// tool lists holds for that call.
type ConfirmationRule string

// The confirmation rules.
const (
	// RuleA: an authoring step changes the active terminal's player view
	// during a broadcast.
	RuleA ConfirmationRule = "A"
	// RuleB: terminal groups are replaced during a broadcast.
	RuleB ConfirmationRule = "B"
	// RuleC: a live action runs during a broadcast.
	RuleC ConfirmationRule = "C"
	// RuleD: anything is deleted or reset.
	RuleD ConfirmationRule = "D"
	// RuleE: the broadcast starts.
	RuleE ConfirmationRule = "E"
	// RuleF: an open session would be replaced.
	RuleF ConfirmationRule = "F"
	// RuleG: a target file exists and would be overwritten.
	RuleG ConfirmationRule = "G"
)

// LongOpMode says when a tool runs as a long operation (an MCP task).
type LongOpMode int

const (
	// LongOpNever: the tool always answers on the same request.
	LongOpNever LongOpMode = iota
	// LongOpAlways: the tool runs as a task for clients with the tasks
	// extension and synchronously for other clients (research R11).
	LongOpAlways
	// LongOpWhenConfirmed: the tool becomes a task only while it waits for a
	// confirmation on the dialog-task or Overseer-card path (research R5).
	LongOpWhenConfirmed
)

// Annotations are the MCP tool annotations of a tool. Each value is meant to
// be sent explicitly, because MCP's default destructiveHint is true.
type Annotations struct {
	ReadOnly    bool
	Idempotent  bool
	Destructive bool
}

// Tool is one catalogue entry of contracts/agent-tools.md. The catalogue is
// static per application version.
type Tool struct {
	// Name is the MCP tool name.
	Name string
	// Title is the short Russian display title.
	Title string
	// Description is the Russian description Claude reads. It names the
	// confirmation rules that apply.
	Description string
	// Request and Result describe the tool's arguments and structured result.
	Request protoreflect.MessageDescriptor
	Result  protoreflect.MessageDescriptor
	// Annotations are the MCP tool annotations.
	Annotations Annotations
	// Meta is the tool's _meta object, or nil.
	Meta map[string]any
	// Rules are the confirmation rules that can apply; empty means the tool
	// never asks.
	Rules []ConfirmationRule
	// Guards are the dependency guard kinds the tool's calls use.
	Guards []GuardKind
	// LongOp says when the tool runs as a long operation.
	LongOp LongOpMode

	requestType protoreflect.MessageType
	resultType  protoreflect.MessageType
}

func (t Tool) clone() Tool {
	t.Meta = maps.Clone(t.Meta)
	t.Rules = slices.Clone(t.Rules)
	t.Guards = slices.Clone(t.Guards)
	return t
}

// Catalogue returns all 20 tools in contract order, whether or not a handler
// serves them.
func Catalogue() []Tool {
	tools := make([]Tool, len(catalogue))
	for i, tool := range catalogue {
		tools[i] = tool.clone()
	}
	return tools
}

func lookupTool(name string) (Tool, bool) {
	for _, tool := range catalogue {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

func newTool(name, title, description string, request, result proto.Message) Tool {
	return Tool{
		Name:        name,
		Title:       title,
		Description: description,
		Request:     request.ProtoReflect().Descriptor(),
		Result:      result.ProtoReflect().Descriptor(),
		requestType: request.ProtoReflect().Type(),
		resultType:  result.ProtoReflect().Type(),
	}
}

func (t Tool) annotate(annotations Annotations) Tool {
	t.Annotations = annotations
	return t
}

func (t Tool) confirm(rules ...ConfirmationRule) Tool {
	t.Rules = rules
	return t
}

func (t Tool) guard(kinds ...GuardKind) Tool {
	t.Guards = kinds
	return t
}

func (t Tool) long(mode LongOpMode) Tool {
	t.LongOp = mode
	return t
}

func (t Tool) meta(meta map[string]any) Tool {
	t.Meta = meta
	return t
}

var (
	readIdempotent = Annotations{ReadOnly: true, Idempotent: true}
	readOnly       = Annotations{ReadOnly: true}
	destructive    = Annotations{Destructive: true}
	largeResult    = map[string]any{MetaMaxResultSizeChars: 200000}
)

var catalogue = []Tool{
	newTool("get_status", "Состояние приложения",
		"Возвращает версию приложения, открытую сессию и player-config, идёт ли трансляция, "+
			"какой терминал видят игроки, адреса для игроков, имена сценариев работы (playbooks) и текущие ревизии. "+
			"Начинайте работу с этого вызова: ревизии из ответа передаются в изменяющие инструменты. "+
			"Только чтение. Подтверждение не требуется.",
		&agentv1.GetStatusRequest{}, &agentv1.StatusResult{}).
		annotate(readIdempotent),
	newTool("get_session_overview", "Обзор сессии",
		"Краткий обзор открытой сессии, как его показывает дерево Смотрителя, со всеми ID для следующих вызовов: "+
			"терминалы по порядку с узлами меню (вид, название, режим команды, блоки записей), группы терминалов, "+
			"устройства объекта с состояниями, переходами и привязками узлов меню, неисправности с путями восстановления, "+
			"программы восстановления, персонажи player-config и замечания проверки. Тексты не входят: "+
			"полное дерево терминала даёт get_terminal, объект целиком — get_facility. "+
			"Только чтение. Подтверждение не требуется.",
		&agentv1.GetSessionOverviewRequest{}, &agentv1.SessionOverview{}).
		annotate(readIdempotent),
	newTool("get_terminal", "Терминал целиком",
		"Возвращает один терминал со всем деревом меню в форме session JSON и ID его группы. "+
			"Папки, записи и команды имеют ту же форму, что и в apply_authoring_changes. "+
			"Ответ может быть большим. Только чтение. Подтверждение не требуется.",
		&agentv1.GetTerminalRequest{}, &agentv1.TerminalDetail{}).
		annotate(readIdempotent).meta(largeResult),
	newTool("get_facility", "Объект целиком",
		"Возвращает устройства с их состояниями и переходами, диагностические неисправности "+
			"и программы восстановления в форме session JSON, вместе с ревизией объекта. "+
			"Ответ может быть большим. Только чтение. Подтверждение не требуется.",
		&agentv1.GetFacilityRequest{}, &agentv1.FacilityDetail{}).
		annotate(readIdempotent).meta(largeResult),
	newTool("preview_terminal", "Предпросмотр терминала",
		"Показывает, что увидят игроки на терминале, как «Предпросмотр» Смотрителя: текущий вид и, "+
			"по желанию, вид при другом состоянии устройства или при включённой либо выключенной "+
			"неисправности, с отличиями от текущего. Передайте ревизии авторского содержимого и объекта, "+
			"на которые опираетесь; если они устарели, вызов отклоняется с кодом STALE. "+
			"Только чтение. Подтверждение не требуется.",
		&agentv1.PreviewTerminalRequest{}, &agentv1.PreviewTerminalResult{}).
		annotate(readIdempotent),
	newTool("inspect_dependencies", "Зависимости объекта",
		"Находит всё, что ссылается на устройство, состояние, переход, неисправность или программу "+
			"восстановления: команды, условия видимости и доступности, варианты текста, программы. "+
			"Вызывайте перед удалением или переименованием. Только чтение. Подтверждение не требуется.",
		&agentv1.InspectDependenciesRequest{}, &agentv1.InspectDependenciesResult{}).
		annotate(readIdempotent),
	newTool("get_situation", "Игровая ситуация",
		"Текущая ситуация трансляции: активный терминал и где в нём игроки, кто управляет терминалом, "+
			"подключённые игроки и их персонажи, этап взлома, запросы игроков, ждущие решения, "+
			"с текстом подтверждения и последствиями одобрения и отказа, состояние устройств "+
			"и активные неисправности устройств и терминалов. "+
			"Ответов взлома, паролей и другого, чего не показывает Смотритель, здесь нет. "+
			"Только чтение. Подтверждение не требуется.",
		&agentv1.GetSituationRequest{}, &agentv1.GameSituation{}).
		annotate(readOnly),
	newTool("list_player_actions", "История действий игроков",
		"Страница истории действий игроков текущей трансляции по возрастанию номера: время, персонаж, "+
			"вид действия, терминал и пункт, исход. Чтобы получить следующую страницу, передайте "+
			"next_after_sequence в after_sequence и broadcast_id страницы в broadcast_id: номер другой "+
			"трансляции не скрывает записей текущей, а номер больше 0 без broadcast_id отклоняется. "+
			"page_size — не больше 200. История очищается в конце трансляции и хранит не больше "+
			"10 000 записей. Только чтение. Подтверждение не требуется.",
		&agentv1.ListPlayerActionsRequest{}, &agentv1.PlayerActionPage{}).
		annotate(readIdempotent),
	newTool("list_characters", "Персонажи",
		"Состав персонажей player-config (ID, имя, интеллект, перк хакера), игроки, которым они "+
			"назначены, и подключены ли эти игроки, а также roster_digest для change_character. "+
			"Только чтение. Подтверждение не требуется.",
		&agentv1.ListCharactersRequest{}, &agentv1.CharacterList{}).
		annotate(readIdempotent),
	newTool("wait_for_game_event", "Ждать игровое событие",
		"Ждёт следующего события выбранного вида: запроса игрока, ждущего решения, любого действия игрока, "+
			"смены управляющего, подключения или отключения игрока, изменения объекта, конца трансляции. "+
			"timeout_seconds — от 1 до 3600, по умолчанию 600. С after_sequence сначала учитываются уже "+
			"записанные действия после этого номера, и совпадение завершает ожидание сразу. Номер "+
			"относится к трансляции broadcast_id: номер другой трансляции не скрывает действий текущей, "+
			"а номер больше 0 без broadcast_id отклоняется. "+
			"Возвращает событие, новые действия и ситуацию либо «ничего не произошло», когда время вышло. "+
			"Действия приходят одной страницей до 200; more значит, что за ней уже есть ещё. Конец трансляции "+
			"тоже возвращает одну страницу её действий после номера, а история затем очищается: оставшееся за "+
			"страницей теряется, и следующее ожидание с broadcast_id закончившейся трансляции один раз сообщит "+
			"в undeliveredActions, сколько действий так и не попало в ответы. "+
			"Следующее ожидание продолжайте с next_after_sequence и broadcast_id ответа. "+
			"Это долгая операция: клиент с задачами сразу получает её ID и опрашивает tasks/get; "+
			"если задачу не опрашивать 60 секунд, ожидание отменяется. Без задач вызов ждёт не дольше "+
			"50 секунд. Только чтение. Подтверждение не требуется.",
		&agentv1.WaitForGameEventRequest{}, &agentv1.GameEventResult{}).
		annotate(readOnly).long(LongOpAlways),
	newTool("check_session", "Проверить сессию",
		"Проверяет открытую сессию так же, как «ПРОВЕРИТЬ СЕССИЮ» у Смотрителя. Проблемы мешают игре: "+
			"ошибки проверки, блокировки без восстановления, терминал вне групп или в нескольких группах, "+
			"нет player-config, ошибки персонажей. Заметки стоит просмотреть: недостижимые состояния, "+
			"неиспользуемые переходы, пустое содержимое. Каждая находка указана один раз, с ID объекта, "+
			"а отчёт называет проверенную ревизию. Это долгая операция: клиент с задачами сразу получает "+
			"её ID, без задач вызов выполняется синхронно. Только чтение. Подтверждение не требуется.",
		&agentv1.CheckSessionRequest{}, &agentv1.SessionCheckReport{}).
		annotate(readIdempotent).long(LongOpAlways),
	newTool("apply_authoring_changes", "Изменить содержимое",
		"Применяет от 1 до 500 изменений авторского содержимого одним шагом: терминалы, узлы меню, "+
			"устройства, неисправности, программы восстановления (put создаёт или заменяет, delete удаляет). "+
			"Передайте based_on_authoring_revision из последнего чтения; если содержимое с тех пор "+
			"изменилось, шаг отклоняется с кодом STALE. Неверный шаг не сохраняет ничего и возвращает "+
			"замечания проверки в формулировках Смотрителя. Шаг попадает в историю отмены Смотрителя как "+
			"«CLAUDE: <label>». Подтверждение ведущего: во время трансляции, если шаг меняет то, что игроки "+
			"видят сейчас на активном терминале (правило A); шаг с удалением — всегда (правило D). "+
			"Остальные шаги применяются сразу.",
		&agentv1.ApplyAuthoringChangesRequest{}, &agentv1.AuthoringChangeResult{}).
		annotate(destructive).confirm(RuleA, RuleD).guard(GuardAuthoring).long(LongOpWhenConfirmed),
	newTool("replace_terminal_groups", "Заменить группы терминалов",
		"Заменяет весь список групп терминалов; каждый терминал должен быть ровно в одной группе. "+
			"Передайте based_on_session_revision из последнего чтения; если сессия изменилась, замена "+
			"отклоняется с кодом STALE и списком изменившихся групп. Подтверждение ведущего: во время "+
			"трансляции (правило B), потому что группы задают переходы, которые может запросить управляющий "+
			"игрок; замена, которая убирает группу, — всегда (правило D). Остальные замены применяются сразу.",
		&agentv1.ReplaceTerminalGroupsRequest{}, &agentv1.TerminalGroupsResult{}).
		annotate(destructive).confirm(RuleB, RuleD).guard(GuardGroups).long(LongOpWhenConfirmed),
	newTool("open_session", "Открыть сессию",
		"Открывает файл сессии по абсолютному пути к .json, как «Открыть» у Смотрителя, и загружает "+
			"связанный с ней player-config. Передайте based_on_authoring_revision из последнего чтения "+
			"(0, если сессия не открыта); если содержимое с тех пор изменилось, вызов отклоняется с кодом STALE. "+
			"Во время трансляции вызов отклоняется с кодом BROADCAST_RUNNING. Подтверждение ведущего: если уже "+
			"открыта другая сессия и она будет заменена (правило F).",
		&agentv1.OpenSessionRequest{}, &agentv1.SessionFileResult{}).
		annotate(destructive).confirm(RuleF).guard(GuardAuthoring).long(LongOpWhenConfirmed),
	newTool("create_session", "Создать сессию",
		"Создаёт новую сессию по абсолютному пути к .json в существующей папке вне приложения и его "+
			"данных и открывает её, как «Новая сессия» у Смотрителя. Передайте based_on_authoring_revision из "+
			"последнего чтения (0, если сессия не открыта); если содержимое с тех пор изменилось, вызов "+
			"отклоняется с кодом STALE. Во время трансляции вызов отклоняется с кодом BROADCAST_RUNNING. "+
			"Подтверждение ведущего: если открытая сессия будет заменена "+
			"(правило F) или файл по этому пути уже существует — подтверждение называет его (правило G).",
		&agentv1.CreateSessionRequest{}, &agentv1.SessionFileResult{}).
		annotate(destructive).confirm(RuleF, RuleG).guard(GuardAuthoring, GuardFile).long(LongOpWhenConfirmed),
	newTool("open_player_config", "Открыть player-config",
		"Открывает player-config по абсолютному пути к .json и связывает его с открытой сессией "+
			"относительным путём, как это делает Смотритель. Передайте based_on_authoring_revision из последнего "+
			"чтения; если содержимое с тех пор изменилось, вызов отклоняется с кодом STALE. Во время трансляции "+
			"вызов отклоняется с кодом BROADCAST_RUNNING. Подтверждение не требуется.",
		&agentv1.OpenPlayerConfigRequest{}, &agentv1.PlayerConfigFileResult{}).
		guard(GuardAuthoring),
	newTool("create_player_config", "Создать player-config",
		"Создаёт player-config по абсолютному пути к .json и связывает его с открытой сессией "+
			"относительным путём. Передайте based_on_authoring_revision из последнего чтения; если содержимое "+
			"с тех пор изменилось, вызов отклоняется с кодом STALE. Подтверждение "+
			"ведущего: если файл по этому пути уже существует; подтверждение называет его (правило G).",
		&agentv1.CreatePlayerConfigRequest{}, &agentv1.PlayerConfigFileResult{}).
		annotate(destructive).confirm(RuleG).guard(GuardAuthoring, GuardFile).long(LongOpWhenConfirmed),
	newTool("write_handout_pack", "Собрать пакет ведущего",
		"Проверяет открытую сессию вместе с её player-config, убеждается, что автосохранение сессии "+
			"по её собственному пути завершено, и, если задан run_card_path, пишет сгенерированную "+
			"карточку ведущего .md: решения по командам, переходы терминалов, переходы устройств "+
			"и неисправности. Ваш заголовок (до 16 КиБ) и заметки (всего до 64 КиБ) попадают в карточку "+
			"дословно. Копию сессии в другое место пакет не пишет. Подтверждение ведущего: если файл "+
			"карточки уже существует; подтверждение называет его (правило G).",
		&agentv1.WriteHandoutPackRequest{}, &agentv1.HandoutPackResult{}).
		annotate(destructive).confirm(RuleG).guard(GuardAuthoring, GuardFile).long(LongOpWhenConfirmed),
	newTool("perform_live_action", "Действие в игре",
		"Выполняет одно действие ведущего в живой игре так же, как Смотритель: начать или закончить "+
			"трансляцию, показать или убрать терминал, одобрить или отклонить запрос игрока, выполнить "+
			"переход устройства, задать его состояние, включить или выключить неисправность, сбросить "+
			"устройство, сцену, состояние команды или неудачный взлом, засчитать взлом, передать управление, "+
			"назначить, освободить или перенести персонажа, переименовать игрока. Каждое действие опирается "+
			"на своё состояние; если оно изменилось, действие отклоняется с кодом STALE. Несколько действий "+
			"одного запроса ведущего передайте в then: одно подтверждение назовёт их все, и они применятся "+
			"по порядку; ставьте раньше те, от которых не зависят следующие. Подтверждение "+
			"ведущего: любое действие во время трансляции (правило C); сбросы — всегда (правило D); "+
			"начало трансляции — всегда (правило E).",
		&agentv1.PerformLiveActionRequest{}, &agentv1.LiveActionResult{}).
		annotate(destructive).confirm(RuleC, RuleD, RuleE).
		guard(GuardBroadcast, GuardRequest, GuardFacility, GuardScene, GuardCommandState, GuardHack, GuardSessions).
		long(LongOpWhenConfirmed),
	newTool("change_character", "Изменить персонажа",
		"Добавляет, изменяет или удаляет персонажа в player-config, как редактор персонажей Смотрителя. "+
			"Передайте based_on_roster_digest из list_characters; если состав изменился, вызов отклоняется "+
			"с кодом STALE. Подтверждение ведущего: удаление — всегда (правило D). Во время трансляции состав "+
			"персонажей не меняется, как и в Смотрителе: вызов сразу отклоняется с кодом BROADCAST_RUNNING.",
		&agentv1.ChangeCharacterRequest{}, &agentv1.ChangeCharacterResult{}).
		annotate(destructive).confirm(RuleD).guard(GuardRoster).long(LongOpWhenConfirmed),
}
