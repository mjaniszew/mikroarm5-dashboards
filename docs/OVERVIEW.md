# What is mikroarm5-dashboards

Mikroarm5-dashboards is tiny web application written in Go, and encapsulated in Docker container targeted to work on Mikrotik devices based on 32bit version of arm v5. Dashboards allow user to see Mikrotik statistices regarding hardware, and local network usage.

# Features

1. Login page: 
  - creadentials are being checked by backend service based on env variables: DASHBOARD_USER, DASHBOARD_PASSWORD
2. Home page with main Dashboard:
  - Basic Hardware informations: CPU usage, Memory usage, disk usage, device temperature
  - Basic Network informations: Current IN and OUT summarized from all interfaces, current IN and OUT data summarized from interfaces that are on WAN Interfaces List, if WAN Interfaces List is not defined then nothign is displayed for this section
  - Connected clients tile: number of currently connected wired and wireless clients (devices, by MAC address), linking to the Clients page
  - WAN status tile: shown only when WAN Interfaces List is defined, one entry per listed interface with Online/Offline/Unknown state; online shows uptime, last down and number of outages, offline shows reason, downtime, last up and number of outages, unknown means the interface is not found on the router
    - an interface is offline when it is disabled, its link is down (also PPPoE/LTE/VPN), its DHCP client has no lease, or all of its enabled IPv4 default routes are inactive (gateway unreachable, e.g. check-gateway failed); standby routes with higher distance do not count as failures
    - outage history is kept per interface and saved to the data volume; outages are counted from when the app started tracking the interface, router reboots included, and only for 30 days: with no outage in the last 30 days last down shows "none in 30 days" and the count goes back to 0
3. Network Dashboard page:
  - Table with list of interfaces, containing data: interface name, interface type, current IN data speed, current OUT data speed, and summarised data downloaded and uploaded for last 30 days
  - four graphs above the table, with IN and OUT lines per interface and a toggle button per interface in each graph header:
    - "Traffic (5 min average) · last 24 hours" and "Traffic (2 h average) · last 30 days": average speed in each 5 min / 2 h period
    - "Peak traffic (95th percentile) · last 24 hours", under the 24 hours average graph: for each 5 min period, the 95th percentile of the speeds measured on each poll, so short momentary peaks (the highest 5% of polls) are left out
    - "Peak traffic (top 5 min in 2 h) · last 30 days", under the 30 days average graph: for each 2 h period, the highest 5 min value of the 24 hours peak graph inside it, for IN and OUT separately
    - the peak graphs start empty after an upgrade from a version without them; the average graphs keep their data
  - graphed interfaces are the ones selected by RouterOS Graphing rules (`/tool/graphing/interface`); with no enabled rule, or an enabled `all` rule, every interface except loopback is graphed (max 16)
  - the data is sampled by the app on every poll, kept for max 30 days and saved to the data volume every 30 minutes by default
  - the 95th percentile is exact for POLL_INTERVAL of about 1 s or longer; with faster polling the peak graph shows the 16th highest poll in each 5 min, slightly above the 95th percentile
4. Clients page:
  - two tables, Wired clients and Wireless clients, listing devices currently connected to the local network, containing data: client details (name from DHCP lease comment or host name, and MAC address below it), IP, status, interface, VLAN ID, Wi-Fi name (wireless only, when known), current IN and OUT speed (from the client's point of view), and summarised data downloaded and uploaded for last 30 days
  - IP column: IPv4 address, below it the IPv6 address in a dimmed colour (global address preferred, `No IPv6` when the router knows none) and a `DHCP` / `Static` badge next to them, or under them on narrow screens; `DHCP` means the client has a bound lease on the router's DHCP server (static leases included), `Static` means the address is configured on the device
  - Status column: `Active` / `Inactive` badge and `Last seen` time; a client is active when it showed activity in the past 60 seconds: traffic through the router, a reachable ARP or IPv6 neighbour entry, Wi-Fi activity or a DHCP message; last seen is kept on the data volume for 30 days
  - a client is wireless when it is in the router's Wi-Fi registration table or is seen on an interface from the Wireless Access Point Interfaces List, otherwise it is wired
  - a device with more than one bound DHCP lease (e.g. moved from one VLAN to another, the old lease not expired yet) is listed once per lease until the old lease expires; the old-lease row shows only the activity and live speed of its own address, while the dashboard tile counts the device once
  - a client that has no DHCP lease on the router (in any state) and was last active more than 24 hours ago is not listed, and its 30-day traffic and remembered port are deleted; it is listed again when it shows activity
  - a client that has no active (bound) DHCP lease and no static IP set on the router (static lease or static ARP entry) and has never been seen active (no Last seen) is not listed either, and such clients' data is deleted, also when they are only in the app's data; a quiet static-IP device therefore appears once it shows activity
  - a static IP set on the router (static lease or static ARP entry) keeps a client listed regardless of activity
  - an empty list shows "No Wired Clients" / "No Wireless Clients"
  - a tip at the top of the page says "Click selected Client record to see more details"; clicking a client (or pressing Enter on it) opens its page `client_stats/:id`, where the id is the client's MAC address as 12 lower-case hex digits (e.g. `client_stats/020000000001`); on desktop the mouse pointer turns into a hand over a client record, on touch screens nothing changes
5. Client stats page (`client_stats/:id`, under the Clients menu item):
  - tile with the same data as the client's record in the Clients tables: Client Details (name, MAC address), IP (v4, v6), Status, Interface, VLAN, Wi-Fi (wireless clients), In Speed, Out Speed, Data Received (30 days) and Data Sent (30 days), refreshed like the Clients page
  - graph "Traffic (2 h average) · last 30 days" with Data Received and Data Sent lines (from the client's point of view): the average speed in each 2 h period; a period in which the app was running but the client had no traffic shows 0, a period in which the app was not running is a gap, and the graph starts at the client's first traffic in the last 30 days
  - the history is per device (MAC address): a device listed once per lease (moved to another VLAN) has one page and one graph, its tile shows the current lease
  - a client that is not on the router right now but still has stored data shows its MAC address with "Not connected now" and its graph; an unknown id shows "Client not found"
  - the data is sampled by the app on every poll from the same connection tracking data as the 30-day totals, kept for max 30 days and saved to the data volume every 30 minutes by default; a client that is hidden and forgotten (see above) loses its history too
6. System page:
  - daily, weekly and monthly graphs of CPU usage, memory usage and disk usage, with 5 min, 30 min and 2 h averages like RouterOS Graphing, plus max, average and current values for each graph
  - the data is sampled by the app from /system/resource on every poll, because RouterOS does not expose its graph history through the API
  - history is kept for max 30 days and saved to the data volume every 30 minutes by default
7. Logs page (`/logs`, menu item with a "log" documents icon):
  - live system log of the router (its memory log buffer, by default the last 1000 lines) in a table with the WinBox columns Time, Topics and Message, oldest at the top and newest at the bottom; time is shown as the router reports it, topics like WinBox (`system, info, account`), error and critical lines in red, warning lines in amber
  - refreshed at the same interval as the router is polled (POLL_INTERVAL), timed like the other pages; the log is read from the router only while the page is open and is never stored: every refresh replaces the table
  - the table fills the space left by the menu and the header, only the table scrolls, and its header with the search field stays visible
  - the table follows the newest line on every refresh; after the user scrolls up to read older lines it stays at the same place on refresh (also when old lines drop off the top of the router's buffer) until the user scrolls back to the bottom
  - search field: shows only lines whose message contains the typed text, ignoring upper/lower case (time and topics are not searched; e.g. `12.0.0.1`); the count shows matching / all lines, an empty result shows "No matching logs"; at most the newest 5000 matching lines are shown
  - if the router cannot be read, the last lines stay and a "Logs unavailable" banner is shown until the next successful refresh
8. Settings page:
  - field with possibility to set WAN Interfaces List: comma separated list of interface names defined on mikrotik
  - field with possibility to set Wireless Access Point Interfaces List: comma separated list of interface names where wireless clients are connected (e.g. port of a standalone access point)
  - save button for each field: saves current settings
9. Left sided menu for navigating between pages: Dashboard, Network, Clients, System, Logs, Settings.
  - live data on all pages refreshes at the same interval as the router is polled (env variable POLL_INTERVAL, default 5s), timed to land just after each poll; the home traffic chart always shows the last 2 minutes
10. Secured connection (optional):
  - env variable DASHBOARD_HTTPS (true/false, default false) switches the dashboards from http to https on the same port
  - with https on, a self-signed certificate is generated in memory on every start (nothing written to flash), unless the user provides own `cert.pem` and `key.pem` in the `tls` folder of the data volume, which are then used and never modified (expired or incomplete ones are ignored with a warning)
11. Data retention:
  - data older than 30 days is deleted; at start and then once a day (env variable RETENTION_CHECK_INTERVAL, default 24h) the app deletes older traffic, client (30-day totals and client stats history), System and Network history and WAN outage history, saves the data volume right away when something was removed, and deletes leftover broken or temporary state files older than 30 days
  - while the router clock is not set yet after a boot (before 2026) the check is skipped and nothing is recorded at the wrong date: stored history and totals are kept, live values are still shown, but traffic and samples from those polls are not added to the history or 30-day totals
  - memory stays bounded too: 30-day client totals are kept for at most 2048 devices (least recently seen dropped first, currently connected ones never), the client stats history for at most 256 devices (least recently active dropped first, currently connected ones never), and 30-day interface totals for at most 256 interfaces

# Supported architectures / devices

This app has been built to work in a container on Mikrotik HEX S based on ARMv5 (32bit), but it should work for other Mikrotik devices based on ARMv5 as well.