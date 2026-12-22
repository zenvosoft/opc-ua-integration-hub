// Command opc-ua-integration-hub turns the data of machines from many vendors
// into one common form.
package main

import (
	"log"
	"net"
	"os"

	"zenvosoft.com/opc-ua-integration-hub/internal/domain"
	"zenvosoft.com/opc-ua-integration-hub/internal/handlers"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/auth"
	"zenvosoft.com/opc-ua-integration-hub/internal/platform/web"
	"zenvosoft.com/opc-ua-integration-hub/ui"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	app, err := web.New(web.Config{
		Name:      "OPC UA Integration Hub",
		Tagline:   "Data from machines of many vendors in one common form: the same names, the same units, the same words for their states.",
		Accent:    "#0e7490",
		Port:      8028,
		RoleNames: map[string]string{auth.Operator: "Technician", auth.Supervisor: "Integration engineer"},
		Nav: []web.NavItem{
			{Label: "Dashboard", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Values", Path: "/values", Role: auth.Viewer},
			{Label: "Machines", Path: "/machines", Role: auth.Viewer},
			{Label: "Standards", Path: "/standards", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Settings", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		return err
	}
	svc := domain.New(app.DB, app.Audit)
	if host, _, err := net.SplitHostPort(os.Getenv("ADDR")); err == nil {
		svc.Host = host // as reachable as the web pages, no more
	}
	handlers.Register(app, svc)
	app.OnStart(svc.Start)
	return app.Run()
}
