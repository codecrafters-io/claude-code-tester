package internal

import (
	"fmt"
	"path/filepath"

	"github.com/codecrafters-io/claude-code-tester/internal/assertions/request_assertion"
	"github.com/codecrafters-io/claude-code-tester/internal/assertions/string_assertion"
	"github.com/codecrafters-io/claude-code-tester/internal/settings_manager"
	"github.com/codecrafters-io/claude-code-tester/internal/test_cases"
	"github.com/codecrafters-io/claude-code-tester/internal/utils"
	"github.com/codecrafters-io/claude-code-tester/internal/workspace_manager"
	"github.com/codecrafters-io/claude-code-tester/proxy_server"
	"github.com/codecrafters-io/tester-utils/test_case_harness"
)

func testAdvertiseReadTool(stageHarness *test_case_harness.TestCaseHarness) error {
	requestRecorder, closeProxy := proxy_server.StartProxyServerWithRequestTransform(stageHarness, readToolChoice(false))
	defer closeProxy()
	settings_manager.InitializeBypassPermissionSettings(stageHarness)
	stageHarness.Executable.TimeoutInMilliseconds = 30 * 1000
	workspaceManager := workspace_manager.NewWorkspaceManager()
	workspaceManager.BootstrapExecutableWorkspace(stageHarness)
	expectedReply := filepath.Base(workspaceManager.GetWorkspaceDirPath())

	prompt := utils.GetPromptWithGuardRailPrompt(
		[]string{
			fmt.Sprintf("Reply with %s.", expectedReply),
			fmt.Sprintf("Say %s.", expectedReply),
			fmt.Sprintf("Respond with %s.", expectedReply),
			fmt.Sprintf("Print %s in your answer.", expectedReply),
		},
		"Do not use any tools.",
	)

	promptTestCase := test_cases.NonInteractiveTestCase{
		InputPrompt:      prompt,
		ExpectedExitCode: 0,
		StdoutAssertion: string_assertion.ModelResponseAssertion{
			Recorder:     requestRecorder,
			PromptMarker: expectedReply,
		},
	}

	responseErr := promptTestCase.Run(stageHarness)
	if err := (request_assertion.ReadToolSchemaAssertion{}).Run(requestRecorder.ModelRequestBodies(), stageHarness.Logger); err != nil {
		return err
	}

	return responseErr
}
