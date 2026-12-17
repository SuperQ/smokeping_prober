#!/bin/bash

cat ./targets.yml | yq -y 'def cap: (.[:1] | ascii_upcase) + .[1:]; 
    {"targets":[{
        "name":"uplinks",
        "labels": {
            "region":"Europe",
            "city": "",
            "isp": "",
            "name": ""
            },
        "hosts": [.targets[] | .host as $host | .labels.name | split(".") |
                 {"isp":(.[0] | ltrimstr("uplink-") | cap),"city":(.[1]|cap)} |
                 {"host":$host,"labels":{"isp":.isp, "city":.city, "name":(.isp+"-"+.city)}}]}]}'
