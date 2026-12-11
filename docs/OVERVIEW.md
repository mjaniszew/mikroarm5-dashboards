# What is mikroarm5-dashboards

Mikroarm5-dashboards is tiny web application written in Go, and encapsulated in Docker container targeted to work on Mikrotik devices based on 32bit version of arm v5. Dashboards allow user to see Mikrotik statistices regarding hardware, and local network usage.

# Features

1. Login page: 
  - creadentials are being checked by backend service based on env variables: DASHBOARD_USER, DASHBOARD_PASSWORD
2. Home page with main Dashboard:
  - Basic Hardware informations: CPU usage, Memory usage, disk usage, device temperature
  - Basic Network informations: Current RX summarized from all interfaces, curent TX and RX data summarized from interfaces that are on WAN Interfaces List, if WAN Interfaces List is not defined then nothign is displayed for this section
3. Network Dashboard page:
  - Table with list of interfaces, containing data: interface name, interface type, current RX data speed, current RX data speed, and summarised data downloaded and uploaded for last 30 days
4. Settings page:
  - field with possibility to set WAN Interfaces List: comma separated list of interface names defined on mikrotik
  - save button: saves current settings
5. Left sided menu for navigating between pages.

# Supported architectures / devices

This app has been built to work in a container on Mikrotik HEX S based on ARMv5 (32bit), but it should work for other Mikrotik devices based on ARMv5 as well.