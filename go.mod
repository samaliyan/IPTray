module github.com/samaliyan/IPTray

go 1.22

require (
	golang.org/x/image v0.20.0
	golang.org/x/sys v0.26.0
)

require golang.org/x/text v0.18.0 // indirect

replace golang.org/x/sys => github.com/golang/sys v0.26.0

replace golang.org/x/image => github.com/golang/image v0.20.0

replace golang.org/x/text => github.com/golang/text v0.19.0
