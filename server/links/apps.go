package links

import "github.com/crestalnetwork/intentkit/server/models"

// App is one entry of the code-maintained whitelist of linkable apps.
type App struct {
	// Key is the whitelist key used in APIs and stored on link rows.
	Key         string
	Name        string
	Description string
	// Toolkit is the Composio toolkit slug.
	Toolkit string
	// Level is models.LinkLevelTeam (shared, admin-managed) or
	// models.LinkLevelUser (each member's own).
	Level string
	// Categories are Composio marketplace categories (UI filter tags).
	Categories []string
}

// apps is the whitelist. Order is the display order in the UI and the
// system prompt (user-level apps first).
var apps = []App{
	// User-level apps: each member links their own account.
	{"gmail", "Gmail", "Read, search, and send email with the linked Gmail account",
		"gmail", models.LinkLevelUser, []string{"Collaboration & Communication"}},
	{"outlook", "Outlook", "Read, send, and organize mail and calendar events in the linked Outlook account",
		"outlook", models.LinkLevelUser, []string{"Collaboration & Communication", "Scheduling & Booking"}},
	{"googlecalendar", "Google Calendar", "View, create, and update events in the linked Google Calendar",
		"googlecalendar", models.LinkLevelUser, []string{"Scheduling & Booking"}},
	{"linkedin", "LinkedIn", "Create posts and manage the linked LinkedIn profile",
		"linkedin", models.LinkLevelUser, []string{"Social Media"}},
	// Team-level apps: linked by an admin, shared by the team.
	{"twitter", "Twitter / X", "Post, search, and read tweets with the linked X account",
		"twitter", models.LinkLevelTeam, []string{"Social Media"}},
	{"supabase", "Supabase", "Manage projects, run SQL, and deploy functions in the linked Supabase account",
		"supabase", models.LinkLevelTeam, []string{"Developer Tools & DevOps"}},
	{"notion", "Notion", "Read and write pages and databases in the linked Notion workspace",
		"notion", models.LinkLevelTeam, []string{"Productivity & Project Management", "Document & File Management"}},
	{"airtable", "Airtable", "Read and write records in the linked Airtable bases",
		"airtable", models.LinkLevelTeam, []string{"Productivity & Project Management", "Data & Analytics"}},
	{"googledocs", "Google Docs", "Create and edit documents in the linked Google Docs account",
		"googledocs", models.LinkLevelTeam, []string{"Document & File Management"}},
	{"googlesheets", "Google Sheets", "Read and write spreadsheets in the linked Google Sheets account",
		"googlesheets", models.LinkLevelTeam, []string{"Document & File Management", "Data & Analytics"}},
	{"googleslides", "Google Slides", "Create and edit presentations in the linked Google Slides account",
		"googleslides", models.LinkLevelTeam, []string{"Document & File Management"}},
	{"googledrive", "Google Drive", "Browse, upload, and manage files in the linked Google Drive",
		"googledrive", models.LinkLevelTeam, []string{"Document & File Management"}},
	{"linear", "Linear", "Create and manage issues and projects in the linked Linear workspace",
		"linear", models.LinkLevelTeam, []string{"Productivity & Project Management"}},
	{"github", "GitHub", "Manage repositories, issues, and pull requests with the linked GitHub account",
		"github", models.LinkLevelTeam, []string{"Developer Tools & DevOps"}},
	{"jira", "Jira", "Create and manage issues and boards in the linked Jira site",
		"jira", models.LinkLevelTeam, []string{"Productivity & Project Management"}},
	{"stripe", "Stripe", "Query customers, payments, and invoices in the linked Stripe account",
		"stripe", models.LinkLevelTeam, []string{"Finance & Accounting"}},
}

var (
	appByKey = map[string]*App{}
	// categories are the whitelist's categories in display order.
	categories []string
)

func init() {
	seen := map[string]bool{}
	for i := range apps {
		a := &apps[i]
		appByKey[a.Key] = a
		for _, c := range a.Categories {
			if !seen[c] {
				seen[c] = true
				categories = append(categories, c)
			}
		}
	}
}

// LookupApp returns a whitelisted app.
func LookupApp(key string) (*App, bool) {
	a, ok := appByKey[key]
	return a, ok
}
