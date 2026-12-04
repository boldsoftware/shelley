package claudetool

import (
	"context"
	"net/url"

	"shelley.exe.dev/llm"
)

// ShowWebPageName is the tool that shows the user a web page. Clients
// render its Display: in a web tab where they have one, else as a link.
const ShowWebPageName = "show_web_page"

const showWebPageDescription = `Show the user a web page. Use it after you start or change a web page the user would want to see.
It opens in a web tab beside the chat where the client supports it, otherwise as a link.
Localhost URLs such as http://localhost:3000/foo are fine; clients map them to this machine's public URL.`

const showWebPageSchema = `{
  "type": "object",
  "required": ["url"],
  "properties": {
    "url": {"type": "string", "description": "The page's http or https URL"}
  }
}`

// ShowWebPageDisplay is the Display of a successful show_web_page call.
type ShowWebPageDisplay struct {
	URL string `json:"url"`
}

type showWebPageInput struct {
	URL string `json:"url"`
}

func showWebPageTool() *llm.Tool {
	return &llm.Tool{
		Name:        ShowWebPageName,
		Description: showWebPageDescription,
		InputSchema: llm.MustSchema(showWebPageSchema),
		Run:         llm.RunJSON(runShowWebPage),
	}
}

func runShowWebPage(_ context.Context, in showWebPageInput) llm.ToolOut {
	u, err := url.Parse(in.URL)
	if err != nil {
		return llm.ErrorfToolOut("invalid url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return llm.ErrorfToolOut("url must be http:// or https:// with a host, got %q", in.URL)
	}
	return llm.ToolOut{LLMContent: llm.TextContent("Shown to the user."), Display: ShowWebPageDisplay{URL: in.URL}}
}
