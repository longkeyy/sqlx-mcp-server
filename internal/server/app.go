package server

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"time"

	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
	"github.com/longkeyy/sqlx-mcp-server/internal/dsn"
)

type AppServer struct {
	id        string
	name      string
	memo      string
	db        *sql.DB
	driver    dsn.Driver
	dsnConfig *dsn.Config
	mcpServer *mcpserver.MCPServer
}

func newAppServer(cfg config.DatabaseConfig) (*AppServer, error) {
	dsnConfig, err := dsn.Parse(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("invalid DSN for database %q: %w", cfg.ID, dsn.RedactError(err, cfg.DSN))
	}

	db, err := openConnectionPool(dsnConfig, cfg)
	if err != nil {
		return nil, fmt.Errorf("database %q connection failed: %w", cfg.ID, dsn.RedactError(err, cfg.DSN))
	}

	app := &AppServer{
		id:        cfg.ID,
		name:      cfg.Name,
		memo:      cfg.Memo,
		db:        db,
		driver:    dsnConfig.Driver,
		dsnConfig: dsnConfig,
	}
	app.mcpServer = app.buildMCPServer()
	log.Printf("Successfully connected to database %q (%s): %s", app.id, app.driver, dsn.Mask(dsnConfig.RawDSN))
	return app, nil
}

func openConnectionPool(dsnConfig *dsn.Config, cfg config.DatabaseConfig) (*sql.DB, error) {
	db, err := sql.Open(dsnConfig.SQLDriver, dsnConfig.ConnStr)
	if err != nil {
		return nil, err
	}

	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(2 * time.Minute)

	if err = db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}

	return db, nil
}

func (a *AppServer) close() {
	if a.db != nil {
		_ = a.db.Close()
	}
}

func (a *AppServer) MCPServer() *mcpserver.MCPServer {
	return a.mcpServer
}

func (a *AppServer) buildMCPServer() *mcpserver.MCPServer {
	instanceName := a.name
	if instanceName == "" {
		instanceName = "sql-mcp-" + a.id
	}
	instanceName += " 🚀"

	s := mcpserver.NewMCPServer(instanceName, "1.0.0")

	current := " " + DatabaseContext{
		InstanceID: a.id,
		Database:   a.getCurrentDatabase(),
		Driver:     a.driver,
		Version:    a.getDBVersion(),
		Memo:       a.memo,
	}.Describe()

	s.AddTool(queryTool(QueryDescription+current), a.queryToolHandler)
	s.AddTool(executeTool(ExecuteDescription+current), a.executeToolHandler)
	s.AddTool(listObjectsTool(ListObjectsDescription+current), a.listObjectsToolHandler)
	s.AddTool(describeObjectTool(DescribeObjectDescription+current), a.describeObjectToolHandler)

	return s
}

func BuildAppServers(configs []config.DatabaseConfig) (map[string]*AppServer, error) {
	apps := make(map[string]*AppServer, len(configs))
	for _, config := range configs {
		app, err := newAppServer(config)
		if err != nil {
			for _, existing := range apps {
				existing.close()
			}
			return nil, err
		}
		apps[app.id] = app
	}
	return apps, nil
}

func CloseAppServers(apps map[string]*AppServer) {
	for _, app := range apps {
		app.close()
	}
}

func GetDefaultApp(apps map[string]*AppServer, defaultID string) (*AppServer, error) {
	app := apps[defaultID]
	if app == nil {
		return nil, fmt.Errorf("default database %q was not initialized", defaultID)
	}
	return app, nil
}

func MountHTTPServers(mux *http.ServeMux, apps map[string]*AppServer, defaultID string) error {
	defaultApp, err := GetDefaultApp(apps, defaultID)
	if err != nil {
		return err
	}
	mux.Handle("/mcp", mcpserver.NewStreamableHTTPServer(defaultApp.mcpServer))

	for id, app := range apps {
		mux.Handle("/db/"+id+"/mcp", mcpserver.NewStreamableHTTPServer(app.mcpServer, mcpserver.WithEndpointPath("/db/"+id+"/mcp")))
	}
	return nil
}

func MountSSEServers(mux *http.ServeMux, apps map[string]*AppServer, defaultID string) error {
	defaultApp, err := GetDefaultApp(apps, defaultID)
	if err != nil {
		return err
	}
	defaultSSE := mcpserver.NewSSEServer(defaultApp.mcpServer, mcpserver.WithAppendQueryToMessageEndpoint())
	mux.Handle("/sse", defaultSSE)
	mux.Handle("/message", defaultSSE)

	for id, app := range apps {
		sse := mcpserver.NewSSEServer(
			app.mcpServer,
			mcpserver.WithSSEEndpoint("/db/"+id+"/sse"),
			mcpserver.WithMessageEndpoint("/db/"+id+"/message"),
			mcpserver.WithAppendQueryToMessageEndpoint(),
		)
		mux.Handle("/db/"+id+"/sse", sse)
		mux.Handle("/db/"+id+"/message", sse)
	}
	return nil
}
