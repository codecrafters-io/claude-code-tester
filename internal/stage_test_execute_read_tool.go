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
	"github.com/codecrafters-io/tester-utils/random"
	"github.com/codecrafters-io/tester-utils/test_case_harness"
)

func testExecuteReadTool(stageHarness *test_case_harness.TestCaseHarness) error {
	settings_manager.InitializeBypassPermissionSettings(stageHarness)
	stageHarness.Executable.TimeoutInMilliseconds = 30 * 1000

	workspaceManager := workspace_manager.NewWorkspaceManager()
	workspaceManager.BootstrapExecutableWorkspace(stageHarness)

	fileName := fmt.Sprintf("%s.py", random.RandomWord())
	fileContents := random.RandomElementFromArray([]string{
		"print('Hello, World!')",
		"print('Hello, program!')",
		"print('Hello there!')",
	})
	fileContents += "\n# read-" + filepath.Base(workspaceManager.GetWorkspaceDirPath())
	filePath := filepath.Join(workspaceManager.GetWorkspaceDirPath(), fileName)

	workspaceManager.MustCreateFilesWithLogger(
		[]workspace_manager.WorkspaceFile{
			{
				RelativePath: fileName,
				Content:      fileContents,
				FileMode:     0644,
			},
		},
		stageHarness.Logger,
	)

	prompt := utils.GetPromptWithGuardRailPrompt(
		[]string{
			fmt.Sprintf("What is the content of `%s`?", filePath),
			fmt.Sprintf("Read `%s` and return its contents.", filePath),
			fmt.Sprintf("Show me what is inside `%s`.", filePath),
			fmt.Sprintf("What does `%s` contain?", filePath),
		},
		"Respond with only file contents, no surrounding text/backticks.",
	)

	promptTestCase := test_cases.NonInteractiveTestCase{
		InputPrompt:      prompt,
		ExpectedExitCode: 0,
		StdoutAssertion: string_assertion.ExactMatchAssertion{
			ExpectedValue: fileContents,
		},
	}

	requestRecorder, closeProxy := proxy_server.StartProxyServerWithRequestTransform(stageHarness, readToolChoice(true))
	readErr := promptTestCase.Run(stageHarness)
	closeProxy()
	if err := (request_assertion.ReadToolSchemaAssertion{}).Run(requestRecorder.ModelRequestBodies(), stageHarness.Logger); err != nil {
		return err
	}
	if readErr != nil {
		return readErr
	}

	// This reply differs from the file marker, so always printing the file cannot pass.
	expectedReply := "text-" + filepath.Base(workspaceManager.GetWorkspaceDirPath())
	textRecorder, closeTextProxy := proxy_server.StartProxyServerWithRequestTransform(stageHarness, readToolChoice(false))
	defer closeTextProxy()
	textTestCase := test_cases.NonInteractiveTestCase{
		InputPrompt:      fmt.Sprintf("Reply with %s. Do not use any tools.", expectedReply),
		ExpectedExitCode: 0,
		StdoutAssertion: string_assertion.ModelResponseAssertion{
			Recorder:     textRecorder,
			PromptMarker: expectedReply,
		},
	}
	textErr := textTestCase.Run(stageHarness)
	if len(textRecorder.ModelRequestBodies()) == 0 {
		return fmt.Errorf("Expected the text-only prompt to reach the LLM, but no requests were recorded")
	}
	return textErr
}
