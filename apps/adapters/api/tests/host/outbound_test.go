package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/defos-ai/commander/apps/adapters/api/tests/fakes"
	hostfixtures "github.com/defos-ai/commander/apps/adapters/api/tests/fixtures/host"
	"github.com/defos-ai/commander/framework/agent/action"
	"github.com/defos-ai/commander/framework/domain/outbound"
	"github.com/defos-ai/commander/framework/id"
)

func TestOutboundMessageReachesConsumerWhileItsTaskRuns(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)

	task := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{"banner":"nginx"}`),
		Files: map[string]string{"response.txt": "HTTP/1.1 200 OK"}, Hold: "after"})
	message := stack.AwaitReceived(t, 1)[0]

	if status := stack.Task(t, task.ID).Status; status != "running" {
		t.Fatalf("message arrived only when its task was %s", status)
	}
	if !id.Valid(message.ID) || message.Type != fakes.ReportedType || message.AgentType != "reporting-agent" || message.AgentID != hostfixtures.OutboundAgentID ||
		message.OperationID != task.OperationID || message.TaskID != task.ID || !message.ObservedAt.Equal(fakes.ReportedAt) {
		t.Fatalf("message lost its identity or time: %+v", message)
	}
	if message.AgentType != "reporting-agent" || string(message.Data) != `{"banner":"nginx"}` {
		t.Fatalf("message changed its agent type or data: %s %s", message.AgentType, message.Data)
	}
	if len(message.Files) != 1 || message.Files[0].Name != "response.txt" || message.Files[0].Size != 15 {
		t.Fatalf("message lost its file: %+v", message.Files)
	}
	file := stack.API.Request(t, http.MethodGet, "/api/v1/artifacts/"+message.Files[0].ArtifactID+"/files/"+message.Files[0].FileID, hostfixtures.Authenticate)
	if file.Status != http.StatusOK || file.Body != "HTTP/1.1 200 OK" {
		t.Fatalf("file of a running task can't be read: %d %s", file.Status, file.Body)
	}
	if types := stack.Agent(t).MessageTypes; !slices.Equal(types, []string{fakes.ReportedType}) {
		t.Fatalf("agent does not show the types it sends: %v", types)
	}
	stack.Reporter.Release()
	if outcome := stack.Outcome(t, task.ID); outcome != "" {
		t.Fatalf("accepted message returned an error: %s", outcome)
	}
}

func TestOutboundMessageErrorsReachTheAgent(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)

	undeclared := stack.Report(t, fakes.Report{Type: "observation.other/v1", Data: json.RawMessage(`{}`)})
	tooLarge := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Padding: outbound.MaxMessageSize})
	accepted := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Padding: outbound.MaxMessageSize - 1024})
	received := stack.AwaitReceived(t, 1)

	if outcome := stack.Outcome(t, undeclared.ID); !strings.Contains(outcome, outbound.ErrUndeclaredType.Error()) {
		t.Fatalf("undeclared type: agent got %q", outcome)
	}
	if outcome := stack.Outcome(t, tooLarge.ID); !strings.Contains(outcome, outbound.ErrTooLarge.Error()) {
		t.Fatalf("message above the size limit: agent got %q", outcome)
	}
	if len(received) != 1 || received[0].TaskID != accepted.ID {
		t.Fatalf("a rejected message was forwarded: %+v", received)
	}
}

func TestOutboundFileNamesMatchTheConsumerLimit(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)
	acceptedName := strings.Repeat("é", 200)

	rejected := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`),
		Files: map[string]string{acceptedName + "é": "too long"}})
	accepted := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`),
		Files: map[string]string{acceptedName: "within the limit"}})

	if outcome := stack.Outcome(t, rejected.ID); outcome == "" {
		t.Fatal("a file name above 200 characters was accepted")
	}
	if outcome := stack.Outcome(t, accepted.ID); outcome != "" {
		t.Fatalf("a 200-character file name was refused: %s", outcome)
	}
	received := stack.AwaitReceived(t, 1)
	if len(received) != 1 || received[0].TaskID != accepted.ID || len(received[0].Files) != 1 || received[0].Files[0].Name != acceptedName {
		t.Fatalf("file-name validation changed or forwarded a rejected message: %+v", received)
	}
	assertFinished(t, stack.AwaitFinished(t, rejected.ID, 1), `{"status":"succeeded","message_count":0}`)
	assertFinished(t, stack.AwaitFinished(t, accepted.ID, 1), `{"status":"succeeded","message_count":1}`)
}

func TestOutboundMessagesSurviveRestartsAndAbsentConsumers(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)

	stack.Consumer.Leave()
	waiting := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{"order":"before the consumer"}`)})
	if outcome := stack.Outcome(t, waiting.ID); outcome != "" {
		t.Fatalf("a message without a consumer was refused: %s", outcome)
	}
	stack.Await(t, func() bool { return stack.Consumer.Attempts() != 0 })
	stack.StopController(t)
	stack.Consumer.Arrive()
	stack.Consumer.LoseConfirmations(true)
	stack.StartController(t, stack.Store)
	first := stack.AwaitReceived(t, 1)[0]
	stack.StopController(t)
	unconfirmed := len(stack.Consumer.Received())
	stack.Consumer.LoseConfirmations(false)
	stack.StartController(t, stack.Store)
	received := stack.AwaitReceived(t, unconfirmed+1)

	if first.TaskID != waiting.ID || !received[unconfirmed].Equal(first) {
		t.Fatalf("an unconfirmed message was not repeated unchanged: %+v", received)
	}
	stack.StopController(t)
	stack.StartController(t, stack.Store)
	last := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{"order":"last"}`)})
	received = stack.AwaitReceived(t, unconfirmed+2)
	if received[unconfirmed+1].TaskID != last.ID {
		t.Fatalf("a confirmed message was forwarded again after a restart: %+v", received)
	}
}

func TestOutboundMessageWaitsForTheController(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)
	task := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`), Hold: "before"})
	stack.Await(t, func() bool { return stack.Task(t, task.ID).Status == "running" })

	stack.StopController(t)
	stack.Reporter.Release()
	stack.StartController(t, stack.Store)
	message := stack.AwaitReceived(t, 1)[0]

	if outcome := stack.Outcome(t, task.ID); outcome != "" || message.TaskID != task.ID {
		t.Fatalf("a controller restart lost the message of a running task: %q %+v", outcome, message)
	}
	for _, repeated := range stack.Consumer.Received() {
		if !repeated.Equal(message) {
			t.Fatalf("a repeated request became another message: %+v", repeated)
		}
	}
}

func TestAgentLearnsThatItsControllerForwardsNothing(t *testing.T) {
	stack := hostfixtures.NewOutboundStack(t)
	stack.StopController(t)
	stack.StartController(t, nil)

	task := stack.Report(t, fakes.Report{Type: fakes.ReportedType, Data: json.RawMessage(`{}`)})

	if outcome := stack.Outcome(t, task.ID); outcome != action.ErrOutboundUnavailable.Error() {
		t.Fatalf("a controller without outbound messages answered %q", outcome)
	}
	if received := stack.Consumer.Received(); len(received) != 0 {
		t.Fatalf("a refused message was forwarded: %+v", received)
	}
}
